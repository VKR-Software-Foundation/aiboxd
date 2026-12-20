package assets

import (
	"fmt"
	"path/filepath"
	"strings"

	"aiboxd/internal/adapters/inbound/cli/options/model"
)

const (
	assetsDirFlag      = model.AssetsDirFlag
	installedAssetsDir = "/usr/share/aiboxd/assets"
)

// AssetsDirFlagName is the -assets-dir flag name.
func AssetsDirFlagName() string { return assetsDirFlag }

// InstalledAssetsDir is the default asset root: where an install puts them.
func InstalledAssetsDir() string { return installedAssetsDir }

const (
	demoFirecrackerRel = "firecracker-1.17/release-v1.17.0-x86_64/firecracker-v1.17.0-x86_64"
	demoJailerRel      = "firecracker-1.17/release-v1.17.0-x86_64/jailer-v1.17.0-x86_64"
	demoKernelRel      = "kata/root/opt/kata/share/kata-containers/vmlinux.container"
	demoRootFSRel      = "kata/p1.erofs"
)

// The four relative defaults, exported for the tests that assert the help pages
// derive them from the registration rather than restating them.
const (
	DemoFirecrackerRel = demoFirecrackerRel
	DemoJailerRel      = demoJailerRel
	DemoKernelRel      = demoKernelRel
	DemoRootFSRel      = demoRootFSRel
)

var (
	testAssetsDir string
	tokenPath     string
)

// SetTestAssetRoots points both roots a test may not write to at a test's own
// tree, and returns the func that puts them back.
func SetTestAssetRoots(assetsDir, tokenFile string) (restore func()) {
	prevAssets, prevToken := testAssetsDir, tokenPath
	testAssetsDir, tokenPath = assetsDir, tokenFile
	return func() { testAssetsDir, tokenPath = prevAssets, prevToken }
}

// DefaultAssetsDir is the asset root when no flag and no config file supplies one.
func DefaultAssetsDir() string { return defaultAssetsDir() }

// TestAssetsDir resolves the asset root as a test's seam left it.
func TestAssetsDir() string { return defaultAssetsDir() }

// SetTestAssetsDir points the default asset root at a test's own tree, and
// returns the func that puts it back.
func SetTestAssetsDir(root string) (restore func()) {
	prev := testAssetsDir
	testAssetsDir = root
	return func() { testAssetsDir = prev }
}

// SetTestTokenPath points the generated-token path at a test's own file, and
// returns the func that puts it back.
func SetTestTokenPath(path string) (restore func()) {
	prev := tokenPath
	tokenPath = path
	return func() { tokenPath = prev }
}

func defaultAssetsDir() string {
	if testAssetsDir != "" {
		return testAssetsDir
	}
	return installedAssetsDir
}

// DefaultTokenPath is where a generated token is persisted. The test seam wins.
func DefaultTokenPath() string {
	if tokenPath != "" {
		return tokenPath
	}
	return "/var/lib/aiboxd/token"
}

// Input records one of the four asset flags as an input value and its relative default.
type Input struct {
	Value *model.InputValue
	Rel   string
}

// AssetInputs is the four paths a default can produce, in the startup report's
// order (the binaries first, because a missing binary is the cheapest failure to
// explain).
func AssetInputs(o *model.Options) []Input {
	return []Input{
		{&o.ExecPath, demoFirecrackerRel},
		{&o.JailerPath, demoJailerRel},
		{&o.KernelPath, demoKernelRel},
		{&o.RootFSPath, demoRootFSRel},
	}
}

// ResolveDefaultAssets rewrites o's four asset paths from their root-relative
// default to an absolute path under o.assetsDir, and leaves alone every path
// the operator supplied.
func ResolveDefaultAssets(o *model.Options) error {
	root, err := absoluteAssetsDir(o)
	if err != nil {
		return err
	}
	for _, a := range AssetInputs(o) {
		if a.Value.From.From != model.SourceDefault {
			continue
		}
		a.Value.Value = filepath.Join(root, filepath.FromSlash(a.Rel))
	}
	o.AssetsRoot = root
	return nil
}

func absoluteAssetsDir(o *model.Options) (string, error) {
	dir := o.AssetsDir.Value
	if dir == "" {
		return "", fmt.Errorf("-%s is empty; it is the root the default asset paths are "+
			"resolved against, so it cannot be blank", assetsDirFlag)
	}
	if filepath.IsAbs(dir) {
		return filepath.Clean(dir), nil
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("-%s=%s is relative and cannot be made absolute: %w", assetsDirFlag, dir, err)
	}
	return abs, nil
}

// AssetsRootForReport is the asset root a status line names: empty on a backend
// that has no assets, so the report does not imply a setting the mode ignores.
func AssetsRootForReport(o *model.Options) string {
	if o.Backend != model.BackendReal {
		return ""
	}
	return assetsCommonParent(o)
}

func assetsCommonParent(o *model.Options) string {
	var dirs [][]string
	for _, a := range AssetInputs(o) {
		v := a.Value.Value
		if v == "" {
			return ""
		}
		dirs = append(dirs, segments(filepath.Dir(v)))
	}
	if len(dirs) == 0 {
		return ""
	}
	common := dirs[0]
	for _, d := range dirs[1:] {
		n := 0
		for n < len(common) && n < len(d) && common[n] == d[n] {
			n++
		}
		common = common[:n]
		if n == 0 {
			return ""
		}
	}
	if len(common) == 0 {
		return ""
	}
	return string(filepath.Separator) + filepath.Join(common...)
}

func segments(p string) []string {
	var out []string
	for _, s := range strings.Split(filepath.Clean(p), string(filepath.Separator)) {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}
