// Package config is a shared value slice:
// it owns the -config TOML subset and the flag > environment > file > default precedence.
// It may depend only on the standard library; the rule is enforced by internal/shared/config/tests/imports_test.go.
package config
