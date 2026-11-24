package cmdsys

import (
	"context"
	"strings"
	"testing"
)

type redactInner struct {
	Label string
	Token string `cmd:"secret"`
}

type redactArgs struct {
	User   string
	Pass   string   `cmd:"secret,optional"`
	Tags   []string `cmd:"optional,named-only"`
	Inner  redactInner
	Inners []redactInner `cmd:"optional,named-only"`
}

// flatSecretArgs is redactArgs without the struct fields text cannot bind.
type flatSecretArgs struct {
	User string
	Pass string `cmd:"secret"`
}

type plainArgs struct {
	User string
	N    int `cmd:"optional"`
}

func redactCmd(args any) Command {
	return Command{
		Verb: "t.v", Capability: "t.v", Route: RouteLocal, Args: args,
		Handler: func(context.Context, *Env, any) (any, error) { return nil, nil },
	}
}

// TestAuditArgs_RedactsSecretFields covers every argument form Invoke accepts
// and every shape the Args schema admits: a top-level secret, one in a nested
// struct and one in a slice of structs (text binds only flat Args). JSON keys bind case-insensitively,
// so a lower-case "pass" is still the secret field.
func TestAuditArgs_RedactsSecretFields(t *testing.T) {
	cmd := redactCmd(redactArgs{})
	typed := redactArgs{
		User: "bob", Pass: "p-top", Tags: []string{"a"},
		Inner:  redactInner{Label: "in", Token: "p-inner"},
		Inners: []redactInner{{Label: "s0", Token: "p-slice0"}, {Label: "s1", Token: "p-slice1"}},
	}
	flat := redactCmd(flatSecretArgs{})
	for _, tc := range []struct {
		name    string
		cmd     Command
		raw     any
		secrets []string
		want    []string
	}{
		{"struct", cmd, typed, []string{"p-top", "p-inner", "p-slice0", "p-slice1"},
			[]string{`"User":"bob"`, `"Pass":"[redacted]"`, `"Label":"in","Token":"[redacted]"`, `"Label":"s1","Token":"[redacted]"`, `"Tags":["a"]`}},
		{"pointer", cmd, &typed, []string{"p-top", "p-inner", "p-slice0"}, []string{`"Pass":"[redacted]"`}},
		{"json", cmd, []byte(`{"user":"bob","pass":"p-json","inner":{"token":"p-json-inner"}}`), []string{"p-json", "p-json-inner"},
			[]string{`"User":"bob"`, `"Pass":"[redacted]"`, `"Token":"[redacted]"`}},
		{"positional", flat, "bob p-positional", []string{"p-positional"}, []string{`"User":"bob"`, `"Pass":"[redacted]"`}},
		{"flag", flat, "bob --pass p-flag", []string{"p-flag"}, []string{`"Pass":"[redacted]"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := string(AuditArgs(tc.cmd, tc.raw))
			for _, s := range tc.secrets {
				if strings.Contains(got, s) {
					t.Errorf("AuditArgs = %s, carries secret %q", got, s)
				}
			}
			for _, w := range tc.want {
				if !strings.Contains(got, w) {
					t.Errorf("AuditArgs = %s, want it to contain %s", got, w)
				}
			}
		})
	}
	if typed.Pass != "p-top" || typed.Inners[0].Token != "p-slice0" {
		t.Fatalf("AuditArgs mutated the caller's args: %+v", typed)
	}
}

// TestAuditArgs_SecretVerbFailsClosed: arguments a secret-bearing verb cannot
// read against its schema are recorded as a single marker, because unparsed
// text may still hold the secret.
func TestAuditArgs_SecretVerbFailsClosed(t *testing.T) {
	cmd := redactCmd(flatSecretArgs{})
	for _, raw := range []any{`bob "unterminated p-bad`, "bob --PASS=p-bad", []byte(`{"pass":`), plainArgs{User: "p-bad"}} {
		if got := string(AuditArgs(cmd, raw)); got != `"[redacted]"` {
			t.Errorf("AuditArgs(%#v) = %s, want the whole-record marker", raw, got)
		}
	}
}

// TestAuditArgs_NoSecretUnchanged: a verb without secret fields records its
// arguments exactly as they marshal, unparsed. A verb without Args, or a
// call without args, records nothing.
func TestAuditArgs_NoSecretUnchanged(t *testing.T) {
	cmd := redactCmd(plainArgs{})
	if got := string(AuditArgs(cmd, "bob 3")); got != `"bob 3"` {
		t.Errorf("text args = %s, want them as given", got)
	}
	if got := string(AuditArgs(cmd, plainArgs{User: "bob", N: 3})); got != `{"User":"bob","N":3}` {
		t.Errorf("struct args = %s", got)
	}
	if got := AuditArgs(redactCmd(nil), "x"); got != nil {
		t.Errorf("verb without Args recorded %s", got)
	}
	if got := AuditArgs(cmd, nil); got != nil {
		t.Errorf("nil args recorded %s", got)
	}
}

// TestSchemaOf_SecretNeedsPlainString: cmd:"secret" is admitted only on a
// plain string field, the one shape the console prompt and the audit
// redaction both handle.
func TestSchemaOf_SecretNeedsPlainString(t *testing.T) {
	type secretInt struct {
		PIN int `cmd:"secret"`
	}
	type secretEnum struct {
		Mode string `cmd:"secret,enum=a|b"`
	}
	type secretSlice struct {
		Keys []string `cmd:"secret"`
	}
	for _, v := range []any{secretInt{}, secretEnum{}, secretSlice{}} {
		if _, err := SchemaOf(v); err == nil || !strings.Contains(err.Error(), "secret") {
			t.Errorf("SchemaOf(%T) err = %v, want a cmd:\"secret\" rejection", v, err)
		}
		if err := NewRegistry().Register(redactCmd(v)); err == nil {
			t.Errorf("Register accepted %T", v)
		}
	}
}
