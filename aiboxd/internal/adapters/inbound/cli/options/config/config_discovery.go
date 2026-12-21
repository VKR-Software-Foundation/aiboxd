package config

import (
	"os"
	"strings"
)

const installedConfigPath = "/etc/aiboxd/config.toml"

var defaultConfigPath = installedConfigPath

// InstalledConfigPath is the path a package install writes the settings file to.
func InstalledConfigPath() string { return installedConfigPath }

// DefaultConfigPath is the path default-config discovery currently consults.
func DefaultConfigPath() string { return defaultConfigPath }

// SetTestDefaultConfigPath points discovery at path and returns a restore func.
// An empty path disables discovery.
func SetTestDefaultConfigPath(path string) func() {
	prev := defaultConfigPath
	defaultConfigPath = path
	return func() { defaultConfigPath = prev }
}

// ApplyDefaultConfig returns rootArgs with -config <default> appended when the
// installed config exists and rootArgs names no config file. It never mutates
// rootArgs.
func ApplyDefaultConfig(rootArgs []string) []string {
	if defaultConfigPath == "" || hasConfigFlag(rootArgs) {
		return rootArgs
	}
	if _, err := os.Stat(defaultConfigPath); err != nil && os.IsNotExist(err) {
		return rootArgs
	}
	out := make([]string, 0, len(rootArgs)+2)
	out = append(out, rootArgs...)
	return append(out, "-config", defaultConfigPath)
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
