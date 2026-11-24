// Package archtest holds source-level tests that enforce repository-wide
// rules no single package's tests can see: they parse the module's Go files
// and fail when a construct breaks a rule wherever it appears.
//
// The package has no non-test code. Each rule is one test that walks the
// module from its root, so a new package or example is covered the moment
// it exists, with nothing to register.
package archtest
