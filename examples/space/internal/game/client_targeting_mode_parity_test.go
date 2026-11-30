package game

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// clientTargetingModeFile holds the web client's hand-mirrored TargetingMode
// enum. The generated SDK does not emit it because it is not a wire type.
const clientTargetingModeFile = "../../web/src/ui/ability-bar.ts"

var (
	tsTargetingModeEnumRe   = regexp.MustCompile(`(?s)export enum TargetingMode \{(.*?)\}`)
	tsTargetingModeMemberRe = regexp.MustCompile(`(\w+)\s*=\s*(\d+)`)
)

// TestClientTargetingModesMatchServer pins the web client's TargetingMode
// enum to the server's item.TargetingMode, name for name and value for value
// (Go TargetingSkillshotLine is client SkillshotLine). A server mode the client
// lacks reaches the aim-state machine as an unknown value; ability-bar.test.ts
// then requires isSkillshotMode in input.ts to classify every client member.
// Together they make adding a TargetingMode without classifying it fail.
func TestClientTargetingModesMatchServer(t *testing.T) {
	server := serverTargetingModes(t)
	client := clientTargetingModes(t)
	if len(server) == 0 || len(client) == 0 {
		t.Fatalf("parsed %d server and %d client modes; has a declaration format changed?", len(server), len(client))
	}
	if !maps.Equal(server, client) {
		t.Fatalf("TargetingMode drift:\n server (item.go): %v\n client (%s): %v\n"+
			"add the mode to the client enum and classify it in isSkillshotMode",
			server, clientTargetingModeFile, client)
	}
}

// serverTargetingModes parses the TargetingMode constants from item.go,
// keyed by name without the "Targeting" prefix.
func serverTargetingModes(t *testing.T) map[string]int {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "../item/item.go", nil, 0)
	if err != nil {
		t.Fatalf("parse item.go: %v", err)
	}
	modes := map[string]int{}
	for _, decl := range f.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, spec := range gd.Specs {
			vs := spec.(*ast.ValueSpec)
			if id, ok := vs.Type.(*ast.Ident); !ok || id.Name != "TargetingMode" {
				continue
			}
			for i, name := range vs.Names {
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok || lit.Kind != token.INT {
					t.Fatalf("%s: value is not an integer literal; extend this parser", name.Name)
				}
				v, err := strconv.Atoi(lit.Value)
				if err != nil {
					t.Fatalf("%s: %v", name.Name, err)
				}
				modes[strings.TrimPrefix(name.Name, "Targeting")] = v
			}
		}
	}
	return modes
}

// clientTargetingModes parses the TargetingMode enum members from the client.
func clientTargetingModes(t *testing.T) map[string]int {
	t.Helper()
	b, err := os.ReadFile(clientTargetingModeFile)
	if err != nil {
		t.Fatalf("read %s: %v", clientTargetingModeFile, err)
	}
	body := tsTargetingModeEnumRe.FindSubmatch(b)
	if body == nil {
		t.Fatalf("%s: no `export enum TargetingMode { ... }` found", clientTargetingModeFile)
	}
	modes := map[string]int{}
	for _, m := range tsTargetingModeMemberRe.FindAllSubmatch(body[1], -1) {
		v, err := strconv.Atoi(string(m[2]))
		if err != nil {
			t.Fatalf("%s: %v", m[1], err)
		}
		modes[string(m[1])] = v
	}
	return modes
}
