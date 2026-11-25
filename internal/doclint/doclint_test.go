package doclint

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestDoclint runs every check over the module's live documentation and Go,
// justfile and workflow comments, and fails listing each finding as
// file:line. Fix the document or the comment, never the checker, unless the
// checker is wrong; then pin the fix with a fixture in TestDoclint_Fixtures.
func TestDoclint(t *testing.T) {
	root := moduleRoot(t)
	res, err := lint(root, identifierAllowlist)
	if err != nil {
		t.Fatal(err)
	}
	// A walk that silently checked nothing would pass vacuously. The floors
	// sit well under the counts on 2026-11-25 (35 docs, 721 links, 312
	// citations, 110 identifiers, 262 comment references); citations fall as
	// plan units reach done, so their floor is the lowest.
	floors := map[string]int{
		"docs": 20, checkLink: 300, checkCitation: 100, checkIdentifier: 50, checkComment: 100,
	}
	for k, floor := range floors {
		if res.checked[k] < floor {
			t.Errorf("checked %d %s, want at least %d: the walk is broken", res.checked[k], k, floor)
		}
	}
	for _, f := range res.findings {
		t.Error(f)
	}
	t.Logf("checked %v; %d findings", res.checked, len(res.findings))
}

// TestDoclint_Fixtures pins each rule on a mini-tree under testdata/: every
// planted defect is reported exactly, and the clean tree reports nothing.
func TestDoclint_Fixtures(t *testing.T) {
	cases := []struct {
		dir   string
		allow map[string]string
		want  []string
	}{
		{"clean", map[string]string{"AGENTS.md|Legacy.Removed": "fixture: a removed API named on purpose"}, nil},
		{"dead-link", nil, []string{
			`README.md:3: link: target "docs/missing.md" does not exist`,
			`README.md:5: link: target "docs/gone.md" does not exist`,
		}},
		{"dead-fragment", nil, []string{
			`README.md:3: link: no heading "nope" in docs/a.md`,
			`README.md:3: link: no heading "also-nope" in README.md`,
		}},
		{"citation", nil, []string{
			`AGENTS.md:3: citation: "a.go:99": a.go has 5 lines`,
			`AGENTS.md:3: citation: "nope.go:1": no such file`,
			`AGENTS.md:3: citation: "a.go:2-6": a.go has 5 lines`,
			`AGENTS.md:3: citation: ":50" (a.go): a.go has 5 lines`,
			`docs/programs/p/plan.md:10: citation: "a.go:40": a.go has 5 lines`,
		}},
		{"missing-identifier", map[string]string{"docs/guide.md|Thing.Unused": "fixture: stale entry"}, []string{
			`docs/guide.md:0: identifier: allowlist entry "Thing.Unused" is unused: remove it`,
			`docs/guide.md:3: identifier: "mmokit.Gone": package mmokit has no exported Gone`,
			`docs/guide.md:3: identifier: "Thing.Gone": type Thing has no member Gone`,
			`docs/guide.md:3: identifier: "Gone.Method": no type or field named Gone`,
		}},
		{"comment-refs", nil, []string{
			`code.go:4: comment: MOD-9.9 is not a unit heading in any docs/programs/*/plan.md`,
			`code.go:4: comment: CE-999 is not in docs/roadmap.md or docs/archive/roadmap-2026-08.md`,
			`code.go:4: comment: docs/missing.md does not exist`,
			`code.go:4: comment: docs/a.md#nope: no such heading`,
			`code.go:5: comment: docs/a.md §7: no such section`,
			`justfile:1: comment: MOD-8.8 is not a unit heading in any docs/programs/*/plan.md`,
		}},
		{"misplaced-marker", nil, []string{
			`docs/notes.md:1: citation: the dated-snapshot marker is allowed only on evidence*.md`,
			`docs/notes.md:4: citation: "notes.md:99": docs/notes.md has 4 lines`,
		}},
	}
	for _, tc := range cases {
		t.Run(tc.dir, func(t *testing.T) {
			root, err := filepath.Abs(filepath.Join("testdata", tc.dir))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(root); err != nil {
				t.Fatal(err)
			}
			res, err := lint(root, tc.allow)
			if err != nil {
				t.Fatal(err)
			}
			got := make([]string, len(res.findings))
			for i, f := range res.findings {
				got[i] = f.String()
			}
			want := slices.Clone(tc.want)
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("findings mismatch\ngot:\n  %s\nwant:\n  %s",
					strings.Join(got, "\n  "), strings.Join(want, "\n  "))
			}
		})
	}
}

// TestSlug pins GitHub's heading-anchor rules against headings this
// repository links to.
func TestSlug(t *testing.T) {
	cases := map[string]string{
		"6. Open-items register": "6-open-items-register",
		"0.2 Unit loop":          "02-unit-loop",
		"14. Open-items mapping": "14-open-items-mapping",
		"10. Phase 7: transports and scale rig (deferrable)":               "10-phase-7-transports-and-scale-rig-deferrable",
		"8. Phase 5: thin `Module`, static schema, and codegen":            "8-phase-5-thin-module-static-schema-and-codegen",
		"WS-001 — Prediction quality, scope and 3D (parts 1, 2, 4) · open": "ws-001--prediction-quality-scope-and-3d-parts-1-2-4--open",
		"Archived §7.4 — `NavProvider` seam":                               "archived-74--navprovider-seam",
		"See [the plan](plan.md) and *this*":                               "see-the-plan-and-this",
		"snake_case stays":                                                 "snake_case-stays",
	}
	for in, want := range cases {
		if got := slug(in); got != want {
			t.Errorf("slug(%q) = %q, want %q", in, got, want)
		}
	}
}
