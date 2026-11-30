package cmdsys

import (
	"encoding/json"
	"reflect"
)

// RedactedMarker replaces the value of every cmd:"secret" argument in an
// audit record. It is a JSON string, so a redacted record stays valid JSON
// with the same keys.
const RedactedMarker = "[redacted]"

// redactedArgs is the whole-argument record used when the arguments of a verb
// with secret fields cannot be read against its schema.
var redactedArgs = []byte(`"` + RedactedMarker + `"`)

// AuditArgs returns the JSON that audit records carry for cmd's arguments,
// with every cmd:"secret" field replaced by RedactedMarker. It is the one
// redaction point: the dispatcher's start and done records (every AuditSink,
// on the Invoke and InvokeAsPeer paths, console included) and ext/admin's
// audit ring take their arguments from it, never from the raw value.
//
// raw takes the forms Dispatcher.Invoke accepts: positional or --flag text,
// JSON bytes, or the Args struct or a pointer to it.
//
// The redaction is structural: it follows the Args type's cmd tags, the same
// ones SchemaOf parses into FieldSchema.Secret, through nested structs and
// slices of structs, and never matches on field names or values. A verb whose
// Args carry no secret field is recorded exactly as raw marshals. For a verb
// that does, raw is first read against the schema (JSON keys match
// case-insensitively, positional text binds in field order); when that fails
// the whole record is RedactedMarker, since unparsed text may hold a secret.
// A nil cmd.Args or raw records nothing.
func AuditArgs(cmd Command, raw any) []byte {
	if cmd.Args == nil || raw == nil {
		return nil
	}
	argsType := reflect.TypeOf(cmd.Args)
	if argsType.Kind() == reflect.Pointer {
		argsType = argsType.Elem()
	}
	if !hasSecretField(argsType) {
		b, _ := json.Marshal(raw)
		return b
	}
	v, err := coerceArgs(cmd, raw)
	if err != nil {
		return redactedArgs
	}
	// Redact a deep copy: v may share slices with the caller's value, which
	// the handler still has to read.
	b, err := json.Marshal(v)
	if err != nil {
		return redactedArgs
	}
	cp := reflect.New(argsType)
	if err := json.Unmarshal(b, cp.Interface()); err != nil {
		return redactedArgs
	}
	redactSecrets(cp.Elem())
	out, err := json.Marshal(cp.Interface())
	if err != nil {
		return redactedArgs
	}
	return out
}

// isSecretField reports whether f is marked cmd:"secret". SchemaOf and the
// audit redaction both read the flag through it.
func isSecretField(f reflect.StructField) bool {
	return containsFlag(f.Tag.Get("cmd"), "secret")
}

// hasSecretField reports whether t holds a cmd:"secret" field anywhere in
// the shapes an Args schema admits: nested structs and slices or arrays of
// them.
func hasSecretField(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Slice, reflect.Array:
		return hasSecretField(t.Elem())
	case reflect.Struct:
		for i := range t.NumField() {
			f := t.Field(i)
			if f.IsExported() && (isSecretField(f) || hasSecretField(f.Type)) {
				return true
			}
		}
	}
	return false
}

// redactSecrets overwrites every cmd:"secret" field under v with
// RedactedMarker. SchemaOf admits the flag only on plain string fields; any
// other kind (an Args type that never went through Register) is zeroed.
func redactSecrets(v reflect.Value) {
	switch v.Kind() {
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			redactSecrets(v.Index(i))
		}
	case reflect.Struct:
		t := v.Type()
		for i := range t.NumField() {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			fv := v.Field(i)
			switch {
			case !isSecretField(f):
				redactSecrets(fv)
			case fv.Kind() == reflect.String:
				fv.SetString(RedactedMarker)
			default:
				fv.SetZero()
			}
		}
	}
}
