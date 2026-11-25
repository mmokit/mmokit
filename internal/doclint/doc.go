// Package doclint holds TestDoclint, the documentation lint that ADR-0002
// ("Lint intent") and endstate §15.2 call for: live documentation must not
// point at files, headings, lines or Go identifiers that no longer exist, and
// code comments must not cite doc paths or tracked IDs that do not resolve.
//
// The package has no non-test code. The checker walks the module from its
// root, so a new document or package is covered the moment it exists. Its
// rules, scope and the one opt-out (the dated-snapshot marker on evidence
// files) are documented on the check functions in lint_test.go; fixtures
// under testdata/ pin each rule.
package doclint
