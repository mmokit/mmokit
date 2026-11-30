package engine

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/mmokit/mmokit/pkg/cmdsys"
)

// operatorCaller is the Caller used for all interactive console invocations.
// It holds the global wildcard grant so the operator can run anything.
var operatorCaller = cmdsys.Caller{
	ID:     "console",
	Source: cmdsys.SourceConsole,
	Grants: []cmdsys.Grant{{Pattern: "*.*", Allow: true}},
}

// cmdsysAdapter owns the Registry and Dispatcher that back the Console.
// It provides the REPL entry point Dispatch and bridges typed commands.
type cmdsysAdapter struct {
	Registry   *cmdsys.Registry
	Dispatcher *cmdsys.Dispatcher

	// stdout is the writer the adapter uses for interactive prompts
	// (e.g. password input). Wired from readline.Instance.Stdout() by
	// newConsoleWith so prompts interleave cleanly with the REPL prompt.
	// Unset in tests — out() falls back to os.Stdout.
	stdout io.Writer
}

// out returns the writer the adapter draws prompts onto (typically
// readline's Stdout, which interleaves cleanly with the prompt).
// Falls back to os.Stdout when unset.
func (a *cmdsysAdapter) out() io.Writer {
	if a.stdout != nil {
		return a.stdout
	}
	return os.Stdout
}

func newCmdsysAdapter() *cmdsysAdapter {
	reg := cmdsys.NewRegistry()
	d := cmdsys.NewDispatcher(cmdsys.DispatcherConfig{
		Registry: reg,
	})
	return &cmdsysAdapter{
		Registry:   reg,
		Dispatcher: d,
	}
}

// newCmdsysAdapterWith creates a cmdsysAdapter backed by externally-owned
// Registry and Dispatcher instances. Used by Process.startConsole so the
// console shares the coordinator's command pipeline.
func newCmdsysAdapterWith(reg *cmdsys.Registry, d *cmdsys.Dispatcher) *cmdsysAdapter {
	return &cmdsysAdapter{
		Registry:   reg,
		Dispatcher: d,
	}
}

// registerTyped registers a typed cmdsys.Command. Display metadata
// (Usage, Aliases, Examples) lives on the Command itself.
func (a *cmdsysAdapter) registerTyped(cmd cmdsys.Command) error {
	return a.Registry.Register(cmd)
}

// resolveDottedVerb finds the longest-prefix verb that matches a registered
// command by joining tokens with '.'. Returns the matched verb, the number of
// tokens it consumed, and whether a match was found.
//
// Example: tokens=["auth","session","list","alice"] — the registry has
// "auth.session.list", so this returns ("auth.session.list", 3, true) and
// "alice" is left as the first arg. Without longest-match the typing rule
// "verb + '.' + tokens[1]" only handles two-level verbs, breaking three-plus
// namespaces like auth.user.lock or auth.session.list.
func (a *cmdsysAdapter) resolveDottedVerb(tokens []string) (string, int, bool) {
	for i := len(tokens); i >= 1; i-- {
		candidate := strings.Join(tokens[:i], ".")
		if _, ok := a.Registry.Lookup(candidate); ok {
			return candidate, i, true
		}
	}
	return "", 0, false
}

// groupDispatchArgs is the args type for top-level group dispatcher verbs.
type groupDispatchArgs struct {
	Sub string `cmd:"optional,rest,help=subcommand and arguments"`
}

// registerGroupShim registers a top-level group verb (e.g. "log", "config") that
// re-dispatches to "group.sub rest…" when called as "log status" or "log on cat".
// The verb's category in the help renderer is always derived from the verb
// itself (matching how sub-verbs derive theirs from the namespace prefix), so
// the group and its sub-verbs collapse into a single help section.
func (a *cmdsysAdapter) registerGroupShim(verb, description string) error {
	av := a // capture
	cmd := cmdsys.Command{
		Verb:        verb,
		Capability:  cmdsys.Capability(verb),
		Description: description,
		Route:       cmdsys.RouteLocal,
		Args:        groupDispatchArgs{},
		Result:      nil,
		// Pin the shim's listing form to "<verb>" — auto-derivation would
		// emit "<verb> [<sub>...]" from groupDispatchArgs, which is noisy
		// in top-level help. DisplayVerb handles dots if a future shim
		// is registered at deeper namespaces (e.g. "auth.user").
		Usage: cmdsys.DisplayVerb(verb),
		Handler: func(ctx context.Context, env *cmdsys.Env, raw any) (any, error) {
			args := raw.(groupDispatchArgs)
			sub := strings.TrimSpace(args.Sub)
			if sub == "" {
				// Bare invocation prints the group's help (per-command help
				// with SUBCOMMANDS section appended via RenderHelp).
				fmt.Print(cmdsys.RenderHelp(av.Registry, verb))
				return nil, nil
			}
			// Re-dispatch as "verb.firstword rest…". Note: "verb ?" never
			// reaches here because Dispatcher.Invoke intercepts ? before
			// the handler runs.
			parts := strings.SplitN(sub, " ", 2)
			dotVerb := verb + "." + parts[0]
			rest := ""
			if len(parts) > 1 {
				rest = parts[1]
			}
			output := av.DispatchRaw(dotVerb + " " + rest)
			if output != "" {
				fmt.Print(output)
			}
			return nil, nil
		},
	}
	return a.Registry.Register(cmd)
}

// Dispatch parses raw into (verb, rest), then calls Invoke directly on the
// calling goroutine (the REPL goroutine). Handlers that need game-loop access
// use engine.RunOnLoop internally — the loop stays free to drain other work
// (cell-transfer serializes, neighbor rewires, etc.) while the handler waits.
func (a *cmdsysAdapter) Dispatch(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	// Intercept --json at the adapter so handlers never see it and it never
	// propagates over the wire. Any of --json, "--json ", " --json" works.
	rest, asJSON := stripJSONFlag(raw)
	tokens := strings.Fields(rest)
	if len(tokens) == 0 {
		return ""
	}
	// Longest-match dotted verb: "auth session list alice" finds the
	// registered "auth.session.list" and treats "alice" as the first arg.
	// Falls back to tokens[0] (treated as the verb with the remaining
	// tokens as args) so unknown verbs surface ErrUnknownVerb downstream
	// rather than silently no-oping.
	verb, consumed, found := a.resolveDottedVerb(tokens)
	if !found {
		verb = tokens[0]
		consumed = 1
	}
	argsRest := strings.Join(tokens[consumed:], " ")

	// If the resolved verb has any secret-marked Args fields, parse the
	// non-secret tokens against a schema with secrets stripped, prompt
	// the user for each secret via TTY, then invoke with the typed args
	// struct. The dispatcher's 5s deadline starts AFTER the prompt so a
	// slow typer doesn't blow through the budget before the handler runs.
	// Otherwise fall through to the legacy string-args path.
	cmd, regFound := a.Registry.Lookup(verb)
	if regFound {
		fullSchema, schemaErr := cmdsys.SchemaOf(cmd.Args)
		if schemaErr == nil && hasSecretField(fullSchema) {
			res, err := a.dispatchWithSecrets(cmd, fullSchema, argsRest)
			if err != nil {
				return fmt.Sprintf("  error: %v\n", err)
			}
			return renderDispatchResult(res, asJSON)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res, err := a.Dispatcher.Invoke(ctx, operatorCaller, verb, argsRest)
	if err != nil {
		if err == cmdsys.ErrUnknownVerb {
			return ""
		}
		return fmt.Sprintf("  error: %v\n", err)
	}
	return renderDispatchResult(res, asJSON)
}

// historyLine returns the form of a console line that may be written to the
// history file. A line for a verb with a cmd:"secret" field keeps only its
// verb tokens: Dispatch ignores whatever was typed for the secret and
// prompts for it, but the typed text would otherwise sit in
// data/.console_history in plaintext. Every other line is kept as typed.
func (a *cmdsysAdapter) historyLine(line string) string {
	tokens := strings.Fields(line)
	if len(tokens) == 0 {
		return line
	}
	verb, consumed, found := a.resolveDottedVerb(tokens)
	if !found || consumed >= len(tokens) {
		return line
	}
	cmd, ok := a.Registry.Lookup(verb)
	if !ok {
		return line
	}
	schema, err := cmdsys.SchemaOf(cmd.Args)
	if err != nil || !hasSecretField(schema) {
		return line
	}
	return strings.Join(tokens[:consumed], " ")
}

func hasSecretField(schema cmdsys.Schema) bool {
	for _, f := range schema.Fields {
		if f.Secret {
			return true
		}
	}
	return false
}

// dispatchWithSecrets parses non-secret tokens against a stripped
// schema, TTY-prompts for each secret field, and invokes the dispatcher
// with the typed args value. The Invoke deadline is created AFTER the
// TTY prompt completes so a slow typer doesn't burn the budget before
// the handler runs.
func (a *cmdsysAdapter) dispatchWithSecrets(cmd cmdsys.Command, fullSchema cmdsys.Schema, argsRest string) (cmdsys.Result, error) {
	nonSecret := cmdsys.Schema{StructName: fullSchema.StructName}
	for _, f := range fullSchema.Fields {
		if !f.Secret {
			nonSecret.Fields = append(nonSecret.Fields, f)
		}
	}
	parser := cmdsys.Parser{}
	values, err := parser.Bind(argsRest, nonSecret)
	if err != nil {
		return cmdsys.Result{}, fmt.Errorf("parse args: %w", err)
	}
	if values == nil {
		values = make(map[string]any)
	}
	secrets, err := promptSecretFields(a.out(), fullSchema)
	if err != nil {
		return cmdsys.Result{}, err
	}
	for name, val := range secrets {
		values[name] = val
	}
	typed, err := cmdsys.NewArgs(cmd)
	if err != nil {
		return cmdsys.Result{}, fmt.Errorf("args alloc: %w", err)
	}
	if err := cmdsys.ApplyMap(typed, values); err != nil {
		return cmdsys.Result{}, fmt.Errorf("apply args: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return a.Dispatcher.Invoke(ctx, operatorCaller, cmd.Verb, typed)
}

// stripJSONFlag removes a `--json` token from raw and returns the cleaned
// text plus whether the flag was present.
func stripJSONFlag(raw string) (string, bool) {
	tokens := strings.Fields(raw)
	var kept []string
	found := false
	for _, t := range tokens {
		if t == "--json" {
			found = true
			continue
		}
		kept = append(kept, t)
	}
	if !found {
		return raw, false
	}
	return strings.Join(kept, " "), true
}

// renderDispatchResult renders a cmdsys.Result for the console. Handles
// single-target (the common case) and multi-target (RouteAllHosts etc.)
// outputs, plus --json serialization.
func renderDispatchResult(res cmdsys.Result, asJSON bool) string {
	if asJSON {
		b, err := json.MarshalIndent(res, "", "  ")
		if err != nil {
			return fmt.Sprintf("  error: json marshal: %v\n", err)
		}
		return string(b) + "\n"
	}
	if len(res.PerTarget) == 0 {
		return ""
	}
	if len(res.PerTarget) == 1 {
		tr := res.PerTarget[0]
		if !tr.OK {
			return fmt.Sprintf("  error: %s\n", tr.Error)
		}
		if tr.Result == nil {
			return ""
		}
		if hr, ok := tr.Result.(cmdsys.HelpResult); ok {
			return hr.Text
		}
		return renderResult(tr.Result)
	}
	// Multi-target: render each under a divider so every host's output is
	// visible. Previously only PerTarget[0] was shown — a silent bug that
	// would have hit any RouteAllHosts verb called directly from the REPL.
	var sb strings.Builder
	for _, tr := range res.PerTarget {
		fmt.Fprintf(&sb, "── target=%s ──\n", tr.TargetID)
		if !tr.OK {
			fmt.Fprintf(&sb, "  error: %s\n", tr.Error)
			continue
		}
		if tr.Result == nil {
			fmt.Fprintln(&sb, "  (no result)")
			continue
		}
		if hr, ok := tr.Result.(cmdsys.HelpResult); ok {
			sb.WriteString(hr.Text)
			continue
		}
		sb.WriteString(renderResult(tr.Result))
	}
	return sb.String()
}

// DispatchRaw is like Dispatch but used for internal re-dispatch (e.g. group
// shim routing "cell split" → "cell.split") or in tests.
func (a *cmdsysAdapter) DispatchRaw(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parts := strings.SplitN(raw, " ", 2)
	verb := parts[0]
	rest := ""
	if len(parts) > 1 {
		rest = strings.TrimSpace(parts[1])
	}
	if _, found := a.Registry.Lookup(verb); !found {
		if rest != "" {
			subparts := strings.SplitN(rest, " ", 2)
			candidate := verb + "." + subparts[0]
			if _, found2 := a.Registry.Lookup(candidate); found2 {
				verb = candidate
				if len(subparts) > 1 {
					rest = subparts[1]
				} else {
					rest = ""
				}
			}
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res, err := a.Dispatcher.Invoke(ctx, operatorCaller, verb, rest)
	if err != nil {
		if err == cmdsys.ErrUnknownVerb {
			return ""
		}
		return fmt.Sprintf("  error: %v\n", err)
	}
	if len(res.PerTarget) == 0 {
		return ""
	}
	tr := res.PerTarget[0]
	if !tr.OK {
		return fmt.Sprintf("  error: %s\n", tr.Error)
	}
	if tr.Result == nil {
		return ""
	}
	if hr, ok := tr.Result.(cmdsys.HelpResult); ok {
		return hr.Text
	}
	return renderResult(tr.Result)
}

// promptSecretFields walks the schema for any Secret fields and reads
// their values from the TTY without echo. The returned map is keyed
// by FieldSchema.Name. Returns nil + nil error when no secret fields
// exist.
//
// Non-TTY callers (tests, piped stdin) fall through to a plain
// bufio.Scanner read so test fixtures can pipe values in without
// needing a pty.
func promptSecretFields(out io.Writer, schema cmdsys.Schema) (map[string]string, error) {
	var secrets []cmdsys.FieldSchema
	for _, f := range schema.Fields {
		if f.Secret {
			secrets = append(secrets, f)
		}
	}
	if len(secrets) == 0 {
		return nil, nil
	}
	result := make(map[string]string, len(secrets))
	for _, f := range secrets {
		fmt.Fprintf(out, "%s: ", f.Name)
		var pwd []byte
		if term.IsTerminal(int(os.Stdin.Fd())) {
			b, err := term.ReadPassword(int(os.Stdin.Fd()))
			fmt.Fprintln(out)
			if err != nil {
				return nil, fmt.Errorf("read %s: %w", f.Name, err)
			}
			pwd = b
		} else {
			s := bufio.NewScanner(os.Stdin)
			if !s.Scan() {
				return nil, fmt.Errorf("read %s: no input", f.Name)
			}
			pwd = []byte(strings.TrimSpace(s.Text()))
		}
		if len(pwd) == 0 {
			return nil, fmt.Errorf("%s required", f.Name)
		}
		result[f.Name] = string(pwd)
	}
	return result, nil
}
