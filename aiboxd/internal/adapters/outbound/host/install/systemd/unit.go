package systemd

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"aiboxd/contrib"
	"aiboxd/internal/adapters/outbound/host/install/options"
)

// RenderUnit substitutes the live binary, config and asset paths into the
// embedded unit template.
func RenderUnit(opts *options.Opts, assetsPrefix string, stderr io.Writer) (string, string, int) {
	// The unit template is embedded in the binary, so an installed binary needs
	// no checkout beside it. <BINARY>, <CONFIG_PATH> and <ASSETS_DIR> are
	// substituted with the LIVE paths, never the DESTDIR-prefixed ones.
	tmpl := contrib.ServiceUnit
	for _, placeholder := range []string{"<BINARY>", "<CONFIG_PATH>", "<ASSETS_DIR>"} {
		if !strings.Contains(tmpl, placeholder) {
			fmt.Fprintf(stderr, "aiboxd install: embedded aiboxd.service has no %s placeholder\n", placeholder)
			return "", "", options.ExitFail
		}
	}
	execStart := filepath.Join(opts.Prefix, "bin", "aiboxd")
	// The config path and the asset root are DERIVED from the install options, so
	// a --configdir or --assets-prefix install writes a unit that points at what
	// it actually installed. A hardcoded /etc/aiboxd here is the drift this
	// substitution exists to prevent: the assets would land in one tree and the
	// unit would name another.
	//
	// The binary placeholder is the WHOLE binary path, not a prefix the template
	// appends "/aiboxd" to. The template used to write "<BINARY>/aiboxd" and
	// substitute the prefix, which silently produced ".../bin/aiboxd/aiboxd" for
	// any prefix other than the default. One placeholder, one meaning.
	configPath := filepath.Join(opts.ConfigDir, "config.toml")
	unit := strings.NewReplacer(
		"<BINARY>", execStart,
		"<CONFIG_PATH>", configPath,
		"<ASSETS_DIR>", assetsPrefix,
	).Replace(tmpl)
	return unit, execStart, options.ExitOK
}
