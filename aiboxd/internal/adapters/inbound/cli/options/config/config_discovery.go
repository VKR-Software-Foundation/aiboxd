package config

import (
	"os"
	"strings"
)

const installedConfigPath = "/etc/aiboxd/config.toml"

// InstalledConfigPath is the path a package install writes the settings file to.
func InstalledConfigPath() string { return installedConfigPath }

// DefaultConfigPath is the path default-config discovery consults.
func DefaultConfigPath() string { return installedConfigPath }

// ApplyDefaultConfig returns rootArgs with -config <defaultPath> appended when
// the config exists and rootArgs names no config file. An empty defaultPath
// disables discovery. It never mutates rootArgs.
func ApplyDefaultConfig(rootArgs []string, defaultPath string) []string {
	if defaultPath == "" || hasConfigFlag(rootArgs) {
		return rootArgs
	}
	if _, err := os.Stat(defaultPath); err != nil && os.IsNotExist(err) {
		return rootArgs
	}
	out := make([]string, 0, len(rootArgs)+2)
	out = append(out, rootArgs...)
	return append(out, "-config", defaultPath)
}

func hasConfigFlag(args []string) bool {
	for _, arg := range args {
		if arg == "-config" || arg == "--config" ||
			strings.HasPrefix(arg, "-config=") || strings.HasPrefix(arg, "--config=") {
			return true
		}
	}
	return false
}
