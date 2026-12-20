package options

import (
	"fmt"
	"path/filepath"
	"strings"
)

// This file is the ASSET ROOT: the one decision about where -backend=real's
// default asset paths are looked for.
//
// THE DEFECT IT EXISTS FOR. The four asset flags used to default to paths
// RELATIVE to the process's working directory ("assets/firecracker-1.17/..."),
// and nothing said so. `cd /tmp && aiboxd status -backend=real` then reported
//
//	-backend=real needs -jailer=assets/firecracker-1.17/... (resolved against
//	the working directory to /tmp/assets/firecracker-1.17/...)
//
// and under elevated runs that start in root's home (/var/roothome), the same
// four failed. A service manager starts every unit in / unless the unit says
// otherwise, so contrib/aiboxd.service could not have started at all: a default
// that moves with the working directory is not a default a daemon can have.
//
// THE RESOLUTION ORDER, and why it is this one:
//
//  1. a path from a FLAG or the CONFIG FILE is the operator's own and is used
//     verbatim (made absolute at check time). It is the most specific statement
//     of intent there is, so nothing this file computes may override it;
//  2. otherwise the DEFAULT is the same four relative paths, resolved against
//     -assets-dir, which is itself absolute by the time anything reads it;
//  3. with no -assets-dir at all it resolves against installedAssetsDir, where
//     the shipped assets/ tree is installed. That is a compile-time constant,
//     not a query of the running binary.
//
// WHY NOT os.Executable. Resolving the defaults beside the binary was the other
// candidate, and it is wrong three ways. `go build ./cmd/aiboxd` in aiboxd/
// leaves the executable in aiboxd/, whose parent is aiboxd/ rather than the
// repository root, so filepath.Dir(exe) is not "the tree the assets are in" even
// for the developer it is supposed to help. An installed binary lands in
// /usr/bin, where there is no assets/ tree either — the installed tree is
// /usr/share, a sibling of /usr/bin's parent, which is the special case the
// "-assets-dir" flag exists to state. And a binary's location is not
// configurable: an operator with the assets on another mount has nothing to set.
// A flag is a setting an operator can read in `run -h`, put in the config file
// and override in the unit; the executable's own path is not.
//
// WHY A FAILURE IS LOUD. -backend=real never falls back to the fake (see
// RealAssets). A wrong root therefore has to be a refusal that names the
// ABSOLUTE path it looked at and the setting that moves it, because the failure
// this replaces ("stat assets/...: no such file") named neither.
const (
	// assetsDirFlag is the root flag's name, in one constant so a rename cannot
	// leave an error or a help text naming a flag that no longer exists.
	assetsDirFlag = "assets-dir"

	// installedAssetsDir is the default root. It is absolute on purpose, and it
	// is where `make install` puts the tree the demo proved.
	installedAssetsDir = "/usr/share/aiboxd/assets"
)

// AssetsDirFlagName is the -assets-dir flag name.
func AssetsDirFlagName() string { return assetsDirFlag }

// InstalledAssetsDir is the default asset root: where an install puts them.
func InstalledAssetsDir() string { return installedAssetsDir }

// The four asset paths RELATIVE to the asset root, from demo/jailer-net/run.sh.
// They are DEFAULTS only, and only for -backend=real (the script's FC, JAILER,
// KERNEL and ROOTFS assignments). What is no longer true is that they are
// relative to anything the caller controls: the root above is the only thing
// they hang off, and it is absolute.
const (
	demoFirecrackerRel = "firecracker-1.17/release-v1.17.0-x86_64/firecracker-v1.17.0-x86_64" // run.sh FC=
	demoJailerRel      = "firecracker-1.17/release-v1.17.0-x86_64/jailer-v1.17.0-x86_64"      // run.sh JAILER=
	demoKernelRel      = "kata/root/opt/kata/share/kata-containers/vmlinux.container"         // run.sh KERNEL=
	demoRootFSRel      = "kata/p1.erofs"                                                      // run.sh ROOTFS=
)

// The four relative defaults, exported for the tests that assert the help pages
// derive them from the registration rather than restating them.
const (
	DemoFirecrackerRel = demoFirecrackerRel
	DemoJailerRel      = demoJailerRel
	DemoKernelRel      = demoKernelRel
	DemoRootFSRel      = demoRootFSRel
)

// tokenAssetsDir and tokenPath are the test seams for the two roots a test may
// not write to: the install root (/usr/share) and root's state directory
// (/var/lib). They are variables rather than constants so a test states its
// root instead of touching the host, and they are NEVER assigned outside a test.
var (
	testAssetsDir string
	tokenPath     string
)

// SetTestAssetRoots points both roots a test may not write to at a test's own
// tree, and returns the func that puts them back.
//
// It is the ONE way a test states its roots: the variables above are never
// assigned outside this function, so a test cannot silently leave a seam pointing
// at a directory the next test does not own.
func SetTestAssetRoots(assetsDir, tokenFile string) (restore func()) {
	prevAssets, prevToken := testAssetsDir, tokenPath
	testAssetsDir, tokenPath = assetsDir, tokenFile
	return func() { testAssetsDir, tokenPath = prevAssets, prevToken }
}

// DefaultAssetsDir is the asset root when no flag and no config file supplies one.
func DefaultAssetsDir() string { return defaultAssetsDir() }

// TestAssetsDir resolves the asset root as a test's seam left it. It exists so a
// test in a VERB package can ask what the root resolved to without the variables
// themselves crossing the package line.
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

// defaultAssetsDir is the asset root when no flag and no config file supplies
// one. The test seam wins when a test set it.
func defaultAssetsDir() string {
	if testAssetsDir != "" {
		return testAssetsDir
	}
	return installedAssetsDir
}

// defaultTokenPath is where a generated token is persisted: the unit's
// StateDirectory, beside the chroot base. The test seam wins.
func DefaultTokenPath() string {
	if tokenPath != "" {
		return tokenPath
	}
	return "/var/lib/aiboxd/token"
}

// resolveDefaultAssets rewrites o's four asset paths from their root-relative
// default to an absolute path under o.assetsDir, and leaves alone every path
// the operator supplied.
//
// "SUPPLIED" IS MEASURED, NOT GUESSED: the flag set records each of the four as
// an inputValue, so a value written by the config file, the environment (none
// applies to these) or the command line is distinguishable from the default
// even when it happens to equal it. Comparing against the default string would
// be wrong in the one case that matters — an operator who literally passes the
// default again from a service unit.
//
// It runs ONCE, after the whole chain has been applied, in resolveConfig, so
// every command (run, status, and the pages they print) sees the same absolute
// paths and no later chdir can change their meaning.
func (o *Options) ResolveDefaultAssets() error {
	root, err := o.absoluteAssetsDir()
	if err != nil {
		return err
	}
	for _, a := range o.assetInputs() {
		if a.value.from.from != sourceDefault {
			continue // the operator's own value, used verbatim
		}
		a.value.value = filepath.Join(root, filepath.FromSlash(a.rel))
	}
	o.assetsRoot = root
	return nil
}

// assetInput records one of the four asset flags as an inputValue: the value
// plus the provenance that says whether the OPERATOR supplied it.
type assetInput struct {
	value *inputValue
	rel   string
}

// assetInputs is the four paths a default can produce, in the startup report's
// order (the binaries first, because a missing binary is the cheapest failure to
// explain). One list so resolution and reporting cannot disagree.
func (o *Options) assetInputs() []assetInput {
	return []assetInput{
		{&o.execPath, demoFirecrackerRel},
		{&o.jailerPath, demoJailerRel},
		{&o.kernelPath, demoKernelRel},
		{&o.rootFSPath, demoRootFSRel},
	}
}

// absoluteAssetsDir is -assets-dir made absolute. A relative root is the
// operator's own value, so it is resolved against the working directory — where
// they wrote it — and this is the one and only place that happens.
//
// It is reported as-is when it cannot be made absolute (no working directory):
// the later stat then fails naming the value, which is more useful than a
// refusal about the root's own formatting.
func (o *Options) absoluteAssetsDir() (string, error) {
	dir := o.assetsDir.value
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

// assetsRootForReport is the asset root a status line names: empty on a backend
// that has no assets, so the report does not imply a setting the mode ignores.
//
// IT REPORTS THE SHARED PARENT OF THE FOUR RESOLVED PATHS, not -assets-dir's
// value. Those differ the moment an operator names all four paths explicitly in
// the config file, which is the common deployment: -assets-dir then stays at its
// default and never produces a path, so reporting it names a directory nothing
// reads. The failure that caused was a report saying
// "/usr/share/aiboxd/assets" while the daemon served a tree under /var/lib —
// a status line that describes a setting rather than the system.
//
// The common parent is derived from the values that are ACTUALLY used, so it is
// true whether they came from the root or were supplied one by one. They are
// kept as two rows: the root setting and the directory in use, because an
// operator who set a root needs to see that it took effect.
func (o *Options) AssetsRootForReport() string {
	if o.backend != backendReal {
		return ""
	}
	return o.assetsCommonParent()
}

// assetsCommonParent is the deepest directory containing all four asset paths.
// It is the longest common path prefix of the resolved values, computed on path
// SEGMENTS rather than string bytes: "/var/lib/aiboxd/a" and "/var/lib/aiboxd/ab"
// share the directory "/var/lib/aiboxd", and a byte-wise prefix would wrongly
// report ".../a".
//
// Empty when the paths do not share a directory (one under /opt and one under
// /var), because there is then no single root and naming the nearest ancestor
// would be "/".
func (o *Options) assetsCommonParent() string {
	var dirs [][]string
	for _, a := range o.assetInputs() {
		v := a.value.value
		if v == "" {
			// An empty path means the operator cleared it; it contributes no
			// directory, and the requireAsset check is what reports it.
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

// segments splits an absolute path into its non-empty segments, so comparing two
// paths is a segment comparison and cannot match "/a-b" against "/a".
func segments(p string) []string {
	var out []string
	for _, s := range strings.Split(filepath.Clean(p), string(filepath.Separator)) {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}
