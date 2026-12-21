// Package contrib carries repository files the installed binary must ship.
package contrib

import _ "embed"

// ServiceUnit is the systemd unit template embedded in the binary, so
// `aiboxd install` works from an installed binary with no checkout beside it.
//
//go:embed aiboxd.service
var ServiceUnit string
