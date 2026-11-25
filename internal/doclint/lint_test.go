package doclint

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

// Check names, used as the third field of a finding and as keys of
// result.checked.
const (
	checkLink       = "link"
	checkCitation   = "citation"
	checkIdentifier = "identifier"
	checkComment    = "comment"
)

// snapshotMarker opts a dated evidence snapshot (evidence*.md) out of the
// citation check. It must be the file's first line. Its line numbers were
// checked on the snapshot's date and are deliberately never updated; its links
// are still checked.
const snapshotMarker = "<!-- doclint: dated-snapshot -->"

type finding struct {
	file  string // slash-separated, relative to the root
	line  int
	check string
	msg   string
}

func (f finding) String() string {
	return fmt.Sprintf("%s:%d: %s: %s", f.file, f.line, f.check, f.msg)
}

type result struct {
	findings []finding
	checked  map[string]int // items examined per check, plus "docs"
}

// docRole says which checks apply to a live document.
type docRole struct {
	citations   bool // path:line citations
	identifiers bool // backticked Go identifiers
}

// identifierAllowlist names the backticked dotted tokens in identifier-checked
// documents that are deliberately not Go symbols of this module, keyed by
// "file|token" with the reason. An entry whose token no longer appears, or
// now resolves, is itself a finding.
var identifierAllowlist = map[string]string{
	"AGENTS.md|mmokit.NewCoordinator": "named as a removed API that must not be revived",
	"AGENTS.md|UdpTransport.Connect":  "C# SDK method (csharp/Mmokit.Sdk.Core/UdpTransport.Socket.cs)",
}

// lint runs every check over the tree at root. allow is the identifier
// allowlist (see identifierAllowlist).
func lint(root string, allow map[string]string) (*result, error) {
	l := &linter{
		root:   root,
		res:    &result{checked: map[string]int{}},
		md:     map[string]*mdDoc{},
		lines:  map[string]int{},
		byBase: map[string][]string{},
		allow:  allow,
		used:   map[string]bool{},
	}
	if err := l.indexFiles(); err != nil {
		return nil, err
	}
	docs := l.liveDocs()
	syms, comments, err := l.parseGo()
	if err != nil {
		return nil, err
	}
	l.res.checked["docs"] = len(docs)
	for _, rel := range slices.Sorted(maps.Keys(docs)) {
		d, err := l.doc(rel)
		if err != nil {
			return nil, err
		}
		l.checkLinks(d)
		if docs[rel].citations {
			l.checkCitations(d)
		}
		if docs[rel].identifiers {
			l.checkIdentifiers(d, syms)
		}
	}
	if err := l.checkComments(comments); err != nil {
		return nil, err
	}
	for _, k := range slices.Sorted(maps.Keys(allow)) {
		if !l.used[k] {
			file, tok, _ := strings.Cut(k, "|")
			l.add(file, 0, checkIdentifier, "allowlist entry %q is unused: remove it", tok)
		}
	}
	return l.res, nil
}

type linter struct {
	root   string
	res    *result
	md     map[string]*mdDoc   // parsed Markdown by rel path
	lines  map[string]int      // line counts by rel path
	files  map[string]bool     // every indexed file, rel path
	byBase map[string][]string // basename -> rel paths
	allow  map[string]string   // identifier allowlist, "file|token" -> reason
	used   map[string]bool     // allowlist entries that suppressed a finding
}

func (l *linter) add(file string, line int, check, format string, args ...any) {
	l.res.findings = append(l.res.findings, finding{file, line, check, fmt.Sprintf(format, args...)})
}

// skipDir reports directories the checker never enters: dependency trees,
// dot and underscore directories other than .github (.git, editor state,
// scratch, worktrees), and nested modules. testdata is skipped by liveDocs
// and parseGo, not here, because citations may name files under it.
func skipDir(abs, name string, isRoot bool) bool {
	if isRoot {
		return false
	}
	if name == ".github" {
		return false // CI workflows are cited by path:line
	}
	if name == "node_modules" || name == "vendor" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
		return true
	}
	_, err := os.Stat(filepath.Join(abs, "go.mod"))
	return err == nil
}

func (l *linter) walk(fn func(rel string, d fs.DirEntry) error) error {
	return filepath.WalkDir(l.root, func(abs string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && skipDir(abs, d.Name(), abs == l.root) {
			return filepath.SkipDir
		}
		rel, err := filepath.Rel(l.root, abs)
		if err != nil {
			return err
		}
		return fn(filepath.ToSlash(rel), d)
	})
}

func (l *linter) indexFiles() error {
	l.files = map[string]bool{}
	return l.walk(func(rel string, d fs.DirEntry) error {
		if !d.IsDir() {
			l.files[rel] = true
			b := path.Base(rel)
			l.byBase[b] = append(l.byBase[b], rel)
		}
		return nil
	})
}

func inDir(rel string, dirs ...string) bool {
	for _, d := range dirs {
		if rel == d || strings.HasPrefix(rel, d+"/") || strings.Contains(rel, "/"+d+"/") {
			return true
		}
	}
	return false
}

// liveDocs enumerates the documents in scope (plan MOD-0.37): the root rule
// and contributor files, CHANGELOG.md for links only, docs/*.md,
// docs/adr/*.md, docs/programs/**/*.md, and every other README.md in the
// tree (package, example and SDK READMEs). docs/archive/ is excluded, as are
// testdata, dist and generated trees. Identifiers are checked in AGENTS.md
// and docs/*.md only.
func (l *linter) liveDocs() map[string]docRole {
	docs := map[string]docRole{}
	for _, f := range []string{"AGENTS.md", "CLAUDE.md", "CONTRIBUTING.md", "README.md", "SECURITY.md"} {
		if l.files[f] {
			docs[f] = docRole{citations: true, identifiers: f == "AGENTS.md"}
		}
	}
	if l.files["CHANGELOG.md"] {
		docs["CHANGELOG.md"] = docRole{}
	}
	for rel := range l.files {
		if !strings.HasSuffix(rel, ".md") || strings.HasPrefix(rel, "docs/archive/") {
			continue
		}
		dir := path.Dir(rel)
		switch {
		case dir == "docs":
			docs[rel] = docRole{citations: true, identifiers: true}
		case dir == "docs/adr", strings.HasPrefix(dir, "docs/programs"):
			docs[rel] = docRole{citations: true}
		case path.Base(rel) == "README.md" && dir != "." && !strings.HasPrefix(dir, "docs") &&
			!inDir(rel, "testdata", "dist", "gen"):
			docs[rel] = docRole{citations: true}
		}
	}
	return docs
}

// lineCount returns the number of lines in rel, or -1 when it is not a
// readable regular file.
func (l *linter) lineCount(rel string) int {
	if n, ok := l.lines[rel]; ok {
		return n
	}
	b, err := os.ReadFile(filepath.Join(l.root, filepath.FromSlash(rel)))
	n := -1
	if err == nil {
		n = bytes.Count(b, []byte("\n"))
		if len(b) > 0 && b[len(b)-1] != '\n' {
			n++
		}
	}
	l.lines[rel] = n
	return n
}

func (l *linter) isDir(rel string) bool {
	st, err := os.Stat(filepath.Join(l.root, filepath.FromSlash(rel)))
	return err == nil && st.IsDir()
}

func (l *linter) exists(rel string) bool {
	_, err := os.Stat(filepath.Join(l.root, filepath.FromSlash(rel)))
	return err == nil
}

// ---------------------------------------------------------------- Markdown

type mdDoc struct {
	rel     string
	lines   []string
	code    []bool          // line is inside a fenced code block (or is a fence)
	anchors map[string]bool // heading slugs and explicit <a id/name> anchors
	heads   []string        // heading texts, for § lookups
	done    []bool          // line belongs to a unit whose Status is done
}

var (
	fenceRE     = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})")
	headingRE   = regexp.MustCompile(`^ {0,3}(#{1,6})(?:[ \t]+(.*?))?[ \t]*$`)
	closingRE   = regexp.MustCompile(`[ \t]+#+$`)
	htmlAnchor  = regexp.MustCompile(`<a\s+(?:id|name)="([^"]+)"`)
	unitHeadRE  = regexp.MustCompile(`^#### (MOD-\S+)`)
	statusRE    = regexp.MustCompile(`^- Status:\s*(\S+)`)
	inlineLink  = regexp.MustCompile(`\[(?:[^\[\]]|\[[^\]]*\])*\]\(\s*(<[^>]*>|[^)\s]+)(?:\s+(?:"[^"]*"|'[^']*'|\([^)]*\)))?\s*\)`)
	refDef      = regexp.MustCompile(`^ {0,3}\[([^\]]+)\]:\s*(<[^>]*>|\S+)`)
	schemeRE    = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)
	mdLinkStrip = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	htmlTag     = regexp.MustCompile(`<[^>]+>`)
)

func (l *linter) doc(rel string) (*mdDoc, error) {
	if d, ok := l.md[rel]; ok {
		return d, nil
	}
	b, err := os.ReadFile(filepath.Join(l.root, filepath.FromSlash(rel)))
	if err != nil {
		return nil, err
	}
	d := parseMarkdown(rel, string(b))
	l.md[rel] = d
	return d, nil
}

func parseMarkdown(rel, src string) *mdDoc {
	d := &mdDoc{rel: rel, lines: strings.Split(strings.TrimSuffix(src, "\n"), "\n"), anchors: map[string]bool{}}
	d.code = make([]bool, len(d.lines))
	d.done = make([]bool, len(d.lines))
	seen := map[string]int{}
	fence := ""
	unitDone, unitLevel := false, 0
	for i, line := range d.lines {
		if fence != "" {
			d.code[i] = true
			if m := fenceRE.FindStringSubmatch(line); m != nil && m[1][0] == fence[0] && len(m[1]) >= len(fence) &&
				strings.TrimSpace(line[strings.Index(line, m[1])+len(m[1]):]) == "" {
				fence = ""
			}
			d.done[i] = unitDone
			continue
		}
		if m := fenceRE.FindStringSubmatch(line); m != nil {
			fence = m[1]
			d.code[i] = true
			d.done[i] = unitDone
			continue
		}
		if m := headingRE.FindStringSubmatch(line); m != nil {
			level := len(m[1])
			if unitLevel > 0 && level <= unitLevel {
				unitDone, unitLevel = false, 0
			}
			if unitHeadRE.MatchString(line) {
				unitLevel = level
				unitDone = false
				for _, next := range d.lines[i+1:] {
					if headingRE.MatchString(next) {
						break
					}
					if s := statusRE.FindStringSubmatch(next); s != nil {
						unitDone = s[1] == "done"
						break
					}
				}
			}
			text := closingRE.ReplaceAllString(m[2], "")
			d.heads = append(d.heads, text)
			s := slug(text)
			if n, ok := seen[s]; ok {
				seen[s] = n + 1
				s = fmt.Sprintf("%s-%d", s, n+1)
			} else {
				seen[s] = 0
			}
			d.anchors[s] = true
		}
		for _, m := range htmlAnchor.FindAllStringSubmatch(line, -1) {
			d.anchors[m[1]] = true
		}
		d.done[i] = unitDone
	}
	return d
}

// slug is GitHub's heading anchor: the heading's rendered text, lowercased,
// with every character that is not a letter, mark, number, space, hyphen or
// underscore removed, then each space replaced by a hyphen. Runs of hyphens
// are not collapsed (so "A — B" is "a--b"). Duplicates get -1, -2, ... in
// parseMarkdown.
func slug(heading string) string {
	s := mdLinkStrip.ReplaceAllString(heading, "$1")
	s = htmlTag.ReplaceAllString(s, "")
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == ' ':
			b.WriteByte('-')
		case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r):
			b.WriteRune(r)
		}
	}
	return b.String()
}

// codeSpans returns a line's inline code spans and the line with each span
// blanked out (so link syntax inside code is not read as a link).
func codeSpans(line string) ([]string, string) {
	var spans []string
	blank := []byte(line)
	for i := 0; i < len(line); {
		if line[i] != '`' {
			i++
			continue
		}
		n := 0
		for i+n < len(line) && line[i+n] == '`' {
			n++
		}
		open := strings.Repeat("`", n)
		end := -1
		for j := i + n; j < len(line); {
			k := strings.Index(line[j:], open)
			if k < 0 {
				break
			}
			k += j
			if (k+n == len(line) || line[k+n] != '`') && (k == 0 || line[k-1] != '`' || k == i+n) {
				end = k
				break
			}
			j = k + 1
			for j < len(line) && line[j] == '`' {
				j++
			}
		}
		if end < 0 {
			i += n
			continue
		}
		text := line[i+n : end]
		if len(text) > 1 && text[0] == ' ' && text[len(text)-1] == ' ' && strings.Trim(text, " ") != "" {
			text = text[1 : len(text)-1]
		}
		spans = append(spans, text)
		for k := i; k < end+n; k++ {
			blank[k] = ' '
		}
		i = end + n
	}
	return spans, string(blank)
}

// ------------------------------------------------------------------- links

// checkLinks: every relative link target (inline links, images and reference
// definitions) exists, and a #fragment on a Markdown target names a heading
// in it. URLs with a scheme (http, https, mailto) are not fetched. A
// fragment on a non-Markdown target (GitHub's #L10) is not checked.
func (l *linter) checkLinks(d *mdDoc) {
	for i, line := range d.lines {
		if d.code[i] {
			continue
		}
		_, plain := codeSpans(line)
		var targets []string
		for _, m := range inlineLink.FindAllStringSubmatch(plain, -1) {
			targets = append(targets, m[1])
		}
		if m := refDef.FindStringSubmatch(plain); m != nil {
			targets = append(targets, m[2])
		}
		for _, target := range targets {
			l.res.checked[checkLink]++
			l.checkLink(d, i+1, strings.Trim(target, "<>"))
		}
	}
}

func (l *linter) checkLink(d *mdDoc, line int, target string) {
	if schemeRE.MatchString(target) || strings.HasPrefix(target, "//") {
		return
	}
	p, frag, _ := strings.Cut(target, "#")
	if u, err := url.PathUnescape(p); err == nil {
		p = u
	}
	rel := d.rel
	if p != "" {
		if strings.HasPrefix(p, "/") {
			rel = path.Clean(strings.TrimPrefix(p, "/"))
		} else {
			rel = path.Join(path.Dir(d.rel), p)
		}
		if rel == ".." || strings.HasPrefix(rel, "../") || !l.exists(rel) {
			l.add(d.rel, line, checkLink, "target %q does not exist", p)
			return
		}
	}
	if frag == "" || !strings.HasSuffix(rel, ".md") {
		return
	}
	target2, err := l.doc(rel)
	if err != nil {
		l.add(d.rel, line, checkLink, "cannot read %s: %v", rel, err)
		return
	}
	if !target2.anchors[strings.ToLower(frag)] {
		l.add(d.rel, line, checkLink, "no heading %q in %s", frag, rel)
	}
}

// --------------------------------------------------------------- citations

var (
	// citationRE matches a whole code span `path:N`, `path:a-b` or
	// `path:a,b-c`; the path is optional (a bare `:N` continuation).
	citationRE = regexp.MustCompile(`^([A-Za-z0-9_.][A-Za-z0-9_./-]*)?:(\d+(?:-\d+)?(?:,\d+(?:-\d+)?)*)$`)
)

// bareFileNames are extensionless files that citations name.
var bareFileNames = map[string]bool{"justfile": true, "Makefile": true, "Dockerfile": true, "LICENSE": true}

// pathLike reports whether a token names a file: it has a slash, an
// extension in fileExts, or is a known extensionless file. 127.0.0.1,
// localhost, `flag.Parse` and `Process.mu` are not paths.
func pathLike(p string) bool {
	b := path.Base(p)
	ext := b[strings.LastIndex(b, ".")+1:]
	return strings.Contains(p, "/") || (strings.Contains(b, ".") && fileExts[ext]) || bareFileNames[b]
}

// checkCitations: every backticked `path:line`, `path:a-b` or `path:a,b-c`
// names an existing file with at least that many lines. Content at the line
// is not checked.
//
// Path resolution, first match wins: the repository root, then the citing
// document's directory, then any indexed file whose path ends in /path. For
// that suffix match (bare names such as `mmokit.go:12` or partial paths such
// as `commands/poi.go:85`), candidates under a directory the same line names
// (a backticked directory, or the directory of another backticked file) are
// preferred, and among those the ones directly in it; when several
// candidates remain, the citation passes if any of them is long enough. A bare `:N` continues the most recent backticked path
// earlier on the same line; with no such path (a port such as `:8080`) it is
// not a citation.
//
// Skipped: lines in fenced code; files carrying snapshotMarker (only
// evidence*.md may); lines inside a `#### MOD-...` unit whose Status is
// `done`, whose citations were true when the unit landed.
func (l *linter) checkCitations(d *mdDoc) {
	start := 0
	if len(d.lines) > 0 && strings.TrimSpace(d.lines[0]) == snapshotMarker {
		if strings.HasPrefix(path.Base(d.rel), "evidence") {
			return
		}
		l.add(d.rel, 1, checkCitation, "the dated-snapshot marker is allowed only on evidence*.md")
		start = 1
	}
	for i := start; i < len(d.lines); i++ {
		if d.code[i] || d.done[i] {
			continue
		}
		spans, _ := codeSpans(d.lines[i])
		ctx := l.contextDirs(spans)
		last := "" // most recent resolved or named path on this line
		for _, sp := range spans {
			tok := strings.TrimSpace(sp)
			m := citationRE.FindStringSubmatch(tok)
			if m == nil {
				if pathLike(tok) && !strings.ContainsAny(tok, " =") && !strings.HasPrefix(tok, "-") {
					last = strings.TrimSuffix(tok, "/")
				}
				continue
			}
			p, spec := m[1], m[2]
			cont := p == ""
			if cont {
				if last == "" {
					continue
				}
				p = last
			} else if !pathLike(p) {
				continue
			}
			last = p
			l.res.checked[checkCitation]++
			need := 0
			for _, part := range strings.Split(spec, ",") {
				for _, n := range strings.Split(part, "-") {
					v, _ := strconv.Atoi(n)
					need = max(need, v)
				}
			}
			label := fmt.Sprintf("%q", tok)
			if cont {
				label = fmt.Sprintf("%q (%s)", tok, p)
			}
			cands := l.resolve(d, p, ctx)
			if len(cands) == 0 {
				l.add(d.rel, i+1, checkCitation, "%s: no such file", label)
				continue
			}
			ok := false
			for _, c := range cands {
				if l.lineCount(c) >= need {
					ok = true
					break
				}
			}
			if !ok {
				var have []string
				for _, c := range cands {
					have = append(have, fmt.Sprintf("%s has %d lines", c, l.lineCount(c)))
				}
				l.add(d.rel, i+1, checkCitation, "%s: %s", label, strings.Join(have, ", "))
			}
		}
	}
}

// contextDirs are the directories a line names: backticked directories and
// the directories of backticked files that resolve from the root.
func (l *linter) contextDirs(spans []string) []string {
	var dirs []string
	for _, sp := range spans {
		tok := strings.TrimSpace(sp)
		if m := citationRE.FindStringSubmatch(tok); m != nil {
			tok = m[1]
		}
		tok = strings.TrimSuffix(tok, "/")
		if tok == "" || !strings.Contains(tok, "/") {
			continue
		}
		if l.isDir(tok) {
			dirs = append(dirs, tok)
		} else if l.files[tok] {
			dirs = append(dirs, path.Dir(tok))
		}
	}
	return dirs
}

func (l *linter) resolve(d *mdDoc, p string, ctx []string) []string {
	p = path.Clean(p)
	if l.files[p] {
		return []string{p}
	}
	if q := path.Join(path.Dir(d.rel), p); l.files[q] {
		return []string{q}
	}
	var cands []string
	for _, c := range l.byBase[path.Base(p)] {
		if strings.HasSuffix(c, "/"+p) {
			cands = append(cands, c)
		}
	}
	var near []string
	for _, c := range cands {
		for _, dir := range ctx {
			if strings.HasPrefix(c, dir+"/") {
				near = append(near, c)
				break
			}
		}
	}
	// A candidate directly in a named directory beats one in a subdirectory
	// of it (repo.go over postgres/repo.go when the line names the parent).
	var direct []string
	for _, c := range near {
		if slices.Contains(ctx, path.Dir(c)) {
			direct = append(direct, c)
		}
	}
	switch {
	case len(direct) > 0:
		return direct
	case len(near) > 0:
		return near
	}
	return cands
}

// ------------------------------------------------------------- identifiers

// symbols is a name-level table of the module's non-test Go source.
type symbols struct {
	pkgs       map[string]map[string]bool // package name -> exported top-level names
	types      map[string]map[string]bool // type name -> fields, methods, interface methods
	embeds     map[string][]string        // type name -> embedded type names
	fieldTypes map[string][]string        // field name -> named types of fields so named
}

var (
	identRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)+$`)
	// fileExts end a dotted token that is a file name, not an identifier.
	fileExts = map[string]bool{
		"md": true, "go": true, "mod": true, "sum": true, "json": true, "jsonc": true, "yml": true, "yaml": true,
		"ts": true, "tsx": true, "js": true, "proto": true, "cs": true, "csproj": true, "sh": true, "txt": true,
		"toml": true, "excalidraw": true, "html": true, "sql": true, "wasm": true, "lock": true, "env": true,
		"gitignore": true, "dockerignore": true, "css": true, "svg": true, "png": true, "c": true, "h": true,
	}
)

// checkIdentifiers: backticked dotted Go identifiers in AGENTS.md and
// docs/*.md exist in non-test source. A span is normalized by cutting it at
// the first "(" or "[" (call arguments, type arguments), then must be a
// dotted identifier chain. Forms checked:
//
//   - pkg.Symbol: the head is the name of a package in the module and the
//     second segment is exported; the symbol must be a top-level declaration
//     of some package with that name. A lowercase head that is not a module
//     package (a variable such as `stage.Spawn`, a standard-library package,
//     a console command) is not checked; nor is a second segment that is
//     unexported (a config key such as `admin.self.password`).
//   - Type.Member: an exported head must be a type in the module, or a
//     struct field name whose type is a named type (`Players.OnState`); the
//     member must be a field, method or interface method of it, including
//     members promoted through embedding.
//   - Longer chains (`Engine.Players.ByUsername`) continue through field
//     types while the member is a field of a named type.
//
// File names (a last segment in fileExts) and spans containing spaces,
// slashes or colons are not identifiers.
func (l *linter) checkIdentifiers(d *mdDoc, syms *symbols) {
	for i, line := range d.lines {
		if d.code[i] {
			continue
		}
		spans, _ := codeSpans(line)
		for _, sp := range spans {
			tok := strings.TrimSpace(sp)
			if k := strings.IndexAny(tok, "(["); k >= 0 {
				tok = tok[:k]
			}
			if !identRE.MatchString(tok) {
				continue
			}
			segs := strings.Split(tok, ".")
			if fileExts[segs[len(segs)-1]] {
				continue
			}
			if msg, checked := syms.resolve(segs); checked {
				l.res.checked[checkIdentifier]++
				key := d.rel + "|" + tok
				if msg != "" && l.allow[key] != "" {
					l.used[key] = true
				} else if msg != "" {
					l.add(d.rel, i+1, checkIdentifier, "%q: %s", tok, msg)
				}
			}
		}
	}
}

func exported(s string) bool { return s != "" && unicode.IsUpper([]rune(s)[0]) }

// resolve returns ("", true) when segs names an existing symbol, a message
// and true when it does not, and false when the form is not checked.
func (s *symbols) resolve(segs []string) (string, bool) {
	head := segs[0]
	var cur []string // candidate type names for the next segment
	rest := segs[1:]
	if !exported(head) {
		names, ok := s.pkgs[head]
		if !ok || !exported(segs[1]) {
			return "", false
		}
		if !names[segs[1]] {
			return fmt.Sprintf("package %s has no exported %s", head, segs[1]), true
		}
		if len(segs) == 2 {
			return "", true
		}
		cur, rest = []string{segs[1]}, segs[2:]
	} else {
		if _, ok := s.types[head]; ok {
			cur = []string{head}
		} else if ft := s.fieldTypes[head]; len(ft) > 0 {
			cur = ft
		} else {
			return "no type or field named " + head, true
		}
	}
	for _, member := range rest {
		if !s.hasMember(cur, member) {
			return fmt.Sprintf("type %s has no member %s", strings.Join(cur, "/"), member), true
		}
		cur = s.fieldTypes[member]
		if len(cur) == 0 {
			return "", true
		}
	}
	return "", true
}

func (s *symbols) hasMember(types []string, member string) bool {
	seen := map[string]bool{}
	var has func(t string) bool
	has = func(t string) bool {
		if seen[t] {
			return false
		}
		seen[t] = true
		if s.types[t][member] {
			return true
		}
		for _, e := range s.embeds[t] {
			if has(e) {
				return true
			}
		}
		return false
	}
	for _, t := range types {
		if has(t) {
			return true
		}
	}
	return false
}

// typeName returns the named type an expression refers to, through
// pointers, qualifiers and type arguments.
func typeName(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.StarExpr:
		return typeName(t.X)
	case *ast.SelectorExpr:
		return t.Sel.Name
	case *ast.IndexExpr:
		return typeName(t.X)
	case *ast.IndexListExpr:
		return typeName(t.X)
	}
	return ""
}

type goComment struct {
	file string
	line int
	text string
}

// parseGo builds the symbol table from non-test Go files and collects the
// comments of every Go file except generated ones (gen/ and files with a
// "Code generated ... DO NOT EDIT." header). testdata is skipped.
func (l *linter) parseGo() (*symbols, []goComment, error) {
	syms := &symbols{
		pkgs: map[string]map[string]bool{}, types: map[string]map[string]bool{},
		embeds: map[string][]string{}, fieldTypes: map[string][]string{},
	}
	member := func(t, m string) {
		if syms.types[t] == nil {
			syms.types[t] = map[string]bool{}
		}
		syms.types[t][m] = true
	}
	addFields := func(t string, fl *ast.FieldList) {
		for _, f := range fl.List {
			tn := typeName(f.Type)
			if len(f.Names) == 0 {
				if tn != "" {
					member(t, tn)
					syms.embeds[t] = append(syms.embeds[t], tn)
				}
				continue
			}
			for _, n := range f.Names {
				member(t, n.Name)
				if tn != "" && !slices.Contains(syms.fieldTypes[n.Name], tn) {
					syms.fieldTypes[n.Name] = append(syms.fieldTypes[n.Name], tn)
				}
			}
		}
	}
	var comments []goComment
	fset := token.NewFileSet()
	var files []string
	for rel := range l.files {
		if strings.HasSuffix(rel, ".go") && !inDir(rel, "testdata") {
			files = append(files, rel)
		}
	}
	slices.Sort(files)
	for _, rel := range files {
		src, err := os.ReadFile(filepath.Join(l.root, filepath.FromSlash(rel)))
		if err != nil {
			return nil, nil, err
		}
		f, err := parser.ParseFile(fset, rel, src, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return nil, nil, err
		}
		if !strings.HasPrefix(rel, "gen/") && !ast.IsGenerated(f) {
			for _, cg := range f.Comments {
				for _, c := range cg.List {
					pos := fset.Position(c.Slash)
					for k, text := range strings.Split(c.Text, "\n") {
						comments = append(comments, goComment{rel, pos.Line + k, text})
					}
				}
			}
		}
		if strings.HasSuffix(rel, "_test.go") {
			continue
		}
		pkg := f.Name.Name
		if syms.pkgs[pkg] == nil {
			syms.pkgs[pkg] = map[string]bool{}
		}
		for _, decl := range f.Decls {
			switch dd := decl.(type) {
			case *ast.FuncDecl:
				if dd.Recv == nil {
					syms.pkgs[pkg][dd.Name.Name] = true
				} else if len(dd.Recv.List) > 0 {
					member(typeName(dd.Recv.List[0].Type), dd.Name.Name)
				}
			case *ast.GenDecl:
				for _, sp := range dd.Specs {
					switch s := sp.(type) {
					case *ast.TypeSpec:
						syms.pkgs[pkg][s.Name.Name] = true
					case *ast.ValueSpec:
						for _, n := range s.Names {
							syms.pkgs[pkg][n.Name] = true
						}
					}
				}
			}
		}
		// Members of every named type, including types declared inside a
		// function, and field types of every struct, including anonymous
		// query bundles such as PhysicsSystem's, whose Pos field docs cite
		// as `Pos.Z`.
		ast.Inspect(f, func(n ast.Node) bool {
			if st, ok := n.(*ast.StructType); ok {
				// Fields of anonymous structs too (query bundles passed as
				// type arguments), for the field-name fallback.
				for _, fd := range st.Fields.List {
					tn := typeName(fd.Type)
					for _, name := range fd.Names {
						if tn != "" && !slices.Contains(syms.fieldTypes[name.Name], tn) {
							syms.fieldTypes[name.Name] = append(syms.fieldTypes[name.Name], tn)
						}
					}
				}
				return true
			}
			s, ok := n.(*ast.TypeSpec)
			if !ok {
				return true
			}
			if syms.types[s.Name.Name] == nil {
				syms.types[s.Name.Name] = map[string]bool{}
			}
			switch tt := s.Type.(type) {
			case *ast.StructType:
				addFields(s.Name.Name, tt.Fields)
			case *ast.InterfaceType:
				addFields(s.Name.Name, tt.Methods)
			default:
				// A defined type (type A B) or alias keeps B's members.
				if tn := typeName(s.Type); tn != "" && tn != s.Name.Name {
					syms.embeds[s.Name.Name] = append(syms.embeds[s.Name.Name], tn)
				}
			}
			return true
		})
	}
	for _, rel := range slices.Sorted(maps.Keys(l.files)) {
		if rel == "justfile" || (strings.HasPrefix(rel, ".github/workflows/") && strings.HasSuffix(rel, ".yml")) {
			comments = append(comments, l.hashComments(rel)...)
		}
	}
	return syms, comments, nil
}

// hashComments returns the lines of a justfile or YAML file that are
// whole-line # comments.
func (l *linter) hashComments(rel string) []goComment {
	b, err := os.ReadFile(filepath.Join(l.root, filepath.FromSlash(rel)))
	if err != nil {
		return nil
	}
	var out []goComment
	for i, line := range strings.Split(string(b), "\n") {
		if t := strings.TrimSpace(line); strings.HasPrefix(t, "#") {
			out = append(out, goComment{rel, i + 1, t})
		}
	}
	return out
}

// ---------------------------------------------------------- code comments

var (
	modRE     = regexp.MustCompile(`\bMOD-\d+\.\d+[a-z]?\b`)
	itemRE    = regexp.MustCompile(`\b(?:CE|WS|OSS)-\d+[a-z]?\b`)
	docPathRE = regexp.MustCompile(`\bdocs/[A-Za-z0-9_./-]*[A-Za-z0-9_/-](?:#([A-Za-z0-9_-]+))?(?:\s*§\s*(\d+(?:\.\d+)*))?`)
)

// checkComments: Go comments (all non-generated files, tests included),
// justfile comments and .github/workflows comments that cite
//
//   - a docs/ path: it exists; a #fragment on it names a heading; a § number
//     after it names a numbered heading ("6.7 ..." or "6. ...");
//   - a MOD ID: it is a `#### MOD-...` unit heading in a
//     docs/programs/*/plan.md;
//   - a CE, WS or OSS ID: it appears in docs/roadmap.md (whose §6 is the
//     register) or docs/archive/roadmap-2026-08.md.
func (l *linter) checkComments(comments []goComment) error {
	units := map[string]bool{}
	plans, _ := filepath.Glob(filepath.Join(l.root, "docs", "programs", "*", "plan.md"))
	for _, p := range plans {
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, line := range strings.Split(string(b), "\n") {
			if m := unitHeadRE.FindStringSubmatch(line); m != nil {
				units[m[1]] = true
			}
		}
	}
	items := map[string]bool{}
	for _, rel := range []string{"docs/roadmap.md", "docs/archive/roadmap-2026-08.md"} {
		b, err := os.ReadFile(filepath.Join(l.root, filepath.FromSlash(rel)))
		if err != nil {
			continue
		}
		for _, id := range itemRE.FindAllString(string(b), -1) {
			items[id] = true
		}
	}
	for _, c := range comments {
		for _, id := range modRE.FindAllString(c.text, -1) {
			l.res.checked[checkComment]++
			if !units[id] {
				l.add(c.file, c.line, checkComment, "%s is not a unit heading in any docs/programs/*/plan.md", id)
			}
		}
		for _, id := range itemRE.FindAllString(c.text, -1) {
			l.res.checked[checkComment]++
			if !items[id] {
				l.add(c.file, c.line, checkComment, "%s is not in docs/roadmap.md or docs/archive/roadmap-2026-08.md", id)
			}
		}
		for _, m := range docPathRE.FindAllStringSubmatch(c.text, -1) {
			l.res.checked[checkComment]++
			p := strings.TrimRight(m[0], " ")
			if k := strings.IndexAny(p, "#§ \t"); k >= 0 {
				p = p[:k]
			}
			p = strings.TrimRight(p, ".")
			if !l.exists(strings.TrimSuffix(p, "/")) {
				l.add(c.file, c.line, checkComment, "%s does not exist", p)
				continue
			}
			if !strings.HasSuffix(p, ".md") || (m[1] == "" && m[2] == "") {
				continue
			}
			d, err := l.doc(p)
			if err != nil {
				return err
			}
			if m[1] != "" && !d.anchors[strings.ToLower(m[1])] {
				l.add(c.file, c.line, checkComment, "%s#%s: no such heading", p, m[1])
			}
			if m[2] != "" && !hasSection(d, m[2]) {
				l.add(c.file, c.line, checkComment, "%s §%s: no such section", p, m[2])
			}
		}
	}
	return nil
}

// hasSection reports whether a heading starts with the section number n,
// as "6.7 Title", "6. Title" or "§6.7 Title".
func hasSection(d *mdDoc, n string) bool {
	for _, h := range d.heads {
		h = strings.TrimPrefix(strings.TrimSpace(h), "§")
		if !strings.HasPrefix(h, n) {
			continue
		}
		rest := h[len(n):]
		if rest == "" || rest[0] == ' ' || (rest[0] == '.' && (len(rest) == 1 || rest[1] == ' ')) {
			return true
		}
	}
	return false
}

// moduleRoot walks up from the test's working directory to the go.mod.
func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the test directory")
		}
		dir = parent
	}
}
