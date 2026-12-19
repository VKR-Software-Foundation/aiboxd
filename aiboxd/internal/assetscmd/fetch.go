package assetscmd

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// testPins lets a test substitute the pin for a given path, so seeded content
// and the expected digest come from one source instead of being derived from
// the code under test. Nil in the real binary.
var testPins map[string]string

// pinFor is the pin a file asset is checked against. A test may override it by
// path (testPins); otherwise it is the pinned constant. A symlink has no bytes
// of its own, so it has no pin.
func pinFor(a asset) string {
	if a.isSymlink() {
		return ""
	}
	if testPins != nil {
		if p, ok := testPins[a.Path]; ok {
			return p
		}
	}
	return a.Pin
}

// cmdFetch downloads, extracts and carves every asset.
//
// -force re-downloads even when the installed file already matches its pin.
// -dry-run prints the plan and touches nothing: no network, no files.
func cmdFetch(dir string, args []string, stdout, stderr io.Writer) int {
	fs, help, code := parseAssetsVerb("fetch", args, stdout, stderr)
	if code >= 0 {
		return code
	}
	if help {
		fmt.Fprint(stdout, assetsVerbUsage("fetch"))
		return exitOK
	}
	// Read the flags AFTER Parse: a value read while building the set is the
	// default, so -dry-run would be ignored and -force would always be false
	// (or, worse, always true, depending on the zero value).
	force := fs.Lookup("force").Value.(flag.Getter).Get().(bool)
	dryRun := fs.Lookup("dry-run").Value.(flag.Getter).Get().(bool)

	if dryRun {
		printPlan(dir, stdout)
		fmt.Fprintln(stdout, "dry run: nothing was downloaded, extracted or written")
		return 0
	}

	if err := fetchAll(dir, force, stdout); err != nil {
		fmt.Fprintf(stderr, "FAILED: %v\n", err)
		return 1
	}
	return 0
}

// printPlan is the dry-run output: every output path with its source and pin,
// as data and not as prose, so it can be diffed.
func printPlan(dir string, stdout io.Writer) {
	fmt.Fprintf(stdout, "assets root: %s\n", dir)
	for _, a := range assetPlan(dir) {
		state, actual, _ := inspect(a)
		fmt.Fprintf(stdout, "  output: %s\n", a.Path)
		fmt.Fprintf(stdout, "  state:  %s", state)
		if actual != "-" && actual != "" {
			fmt.Fprintf(stdout, " (%s)", actual)
		}
		fmt.Fprintln(stdout)
		switch {
		case a.isSymlink():
			fmt.Fprintf(stdout, "  action: symlink -> %s\n", a.LinkTarget)
		case a.Group == groupKata && a.Name == "p1.erofs":
			fmt.Fprintf(stdout, "  action: download %s, extract %s, carve partition 1, verify erofs magic\n",
				kataURL, kataDiskImage)
		case a.Group == groupKata:
			fmt.Fprintf(stdout, "  action: download %s, extract %s\n", kataURL, kataMembersDir+a.Name)
		default:
			fmt.Fprintf(stdout, "  action: download %s, extract %s\n", a.URL, a.Name)
		}
		fmt.Fprintf(stdout, "  source: %s\n", sourceLabel(a))
		fmt.Fprintf(stdout, "  pin:    %s\n", pinLabel(a))
	}
}

// sourceLabel is the URL, or "carved from ..." for the erofs, so status and
// the plan agree about where each output comes from.
func sourceLabel(a asset) string {
	if a.Group == groupKata && a.Name == "p1.erofs" {
		return "carved from " + kataDiskImage + " in " + kataURL
	}
	return a.URL
}

// pinLabel names the pin and whether it is published or TOFU.
func pinLabel(a asset) string {
	if a.isSymlink() {
		return "(symlink, no hash)"
	}
	switch {
	case a.Pin == "":
		return "(none pinned, TOFU)"
	case a.Group == groupFirecracker:
		return a.Pin + " (published, SHA256SUMS)"
	default:
		return a.Pin + " (TOFU, observed)"
	}
}

// fetchAll is the real fetch: two archive downloads and their extraction, each
// skipped when its outputs already match their pins.
//
// The idempotence rule: a group is skipped only when EVERY output it produces
// is present and correct. A partially-installed group is repaired, which is
// what makes a second run after an interrupted first run converge instead of
// failing forever on the half-written file.
func fetchAll(dir string, force bool, stdout io.Writer) error {
	plan := assetPlan(dir)

	fc := groupAssets(plan, groupFirecracker)
	fcDone, err := groupPresent(fc, force, stdout)
	if err != nil {
		return err
	}
	if !fcDone {
		if err := fetchFirecrackerGroup(dir, force, stdout); err != nil {
			return err
		}
	}

	kata := groupAssets(plan, groupKata)
	kataDone, err := groupPresent(kata, force, stdout)
	if err != nil {
		return err
	}
	if !kataDone {
		if err := fetchKataGroup(dir, force, stdout); err != nil {
			return err
		}
	}

	// Final gate: everything must now be present and correct, or the run is a
	// failure even though each step reported success.
	for _, a := range plan {
		state, actual, ierr := inspect(a)
		if state != stateOK {
			return fmt.Errorf("%s is %s after fetch (%v)", a.Path, state, ierr)
		}
		if !a.isSymlink() && pinFor(a) != "" && actual != pinFor(a) {
			return fmt.Errorf("%s: sha256 %s does not match the pin %s", a.Path, actual, pinFor(a))
		}
	}
	fmt.Fprintf(stdout, "all %d assets present and verified under %s\n", len(plan), dir)
	return nil
}

// groupAssets filters the plan by group, preserving plan order.
func groupAssets(plan []asset, group string) []asset {
	out := make([]asset, 0, len(plan))
	for _, a := range plan {
		if a.Group == group {
			out = append(out, a)
		}
	}
	return out
}

// groupPresent reports whether every asset in the group is present and
// correct, printing the per-asset line.
//
// A present-but-mismatched file is a HARD ERROR unless -force: silently
// re-downloading over a tampered binary would make a corrupted tree look
// repaired, and the whole point of the pin is that it is checked before
// anything is replaced.
func groupPresent(group []asset, force bool, stdout io.Writer) (bool, error) {
	all := true
	for _, a := range group {
		state, actual, err := inspect(a)
		switch state {
		case stateOK:
			fmt.Fprintf(stdout, "verified %s\n", a.Name)
			continue
		case stateAbsent:
			all = false
			continue
		default:
			if !force {
				return false, fmt.Errorf("%s: %w (re-run with -force to replace it)", a.Path, err)
			}
			fmt.Fprintf(stdout, "replacing %s: %v\n", a.Name, err)
			all = false
		}
		_ = actual
	}
	return all, nil
}

// fetchFirecrackerGroup downloads the Firecracker tgz, extracts the two
// binaries, verifies each against its published hash and installs them.
func fetchFirecrackerGroup(dir string, force bool, stdout io.Writer) error {
	fcRel := filepath.Join(dir, "firecracker-1.17", "release-v"+firecrackerVersion+"-x86_64")
	archive := filepath.Join(dir, "firecracker-1.17",
		"firecracker-v"+firecrackerVersion+"-x86_64.tgz")

	if err := os.MkdirAll(fcRel, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", fcRel, err)
	}
	if err := ensureArchive(archive, firecrackerURL, "firecracker tarball", "", force, stdout); err != nil {
		return err
	}

	for _, a := range groupAssets(assetPlan(dir), groupFirecracker) {
		fmt.Fprintf(stdout, "fetching %s\n", a.Name)
		tmp, err := extractMember(archive, a.Name, stdout)
		if err != nil {
			return err
		}
		if err := installTmp(tmp, a.Path, pinFor(a), 0o755); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "installed %s\n", a.Path)
	}
	return nil
}

// fetchKataGroup downloads the kata tar.zst, extracts the kernel and its
// symlink, and carves p1.erofs out of the disk image member.
//
// The disk image is extracted to a temp file first: the carve is a random
// access over it, and the archive is a stream. The temp file is removed on
// every path, including failure.
func fetchKataGroup(dir string, force bool, stdout io.Writer) error {
	archive := filepath.Join(dir, "kata", "kata-static-"+kataVersion+"-amd64.tar.zst")
	kernelDir := filepath.Join(dir, "kata", "root", filepath.FromSlash(kataMembersDir))
	erofsPath := filepath.Join(dir, "kata", "p1.erofs")

	if err := os.MkdirAll(kernelDir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", kernelDir, err)
	}
	if err := ensureArchive(archive, kataURL, "kata tarball", kataTarballSHA256, force, stdout); err != nil {
		return err
	}

	kernelPath := filepath.Join(kernelDir, kataKernelName)
	kernelOK := false
	if state, _, _ := inspect(asset{Path: kernelPath, Pin: kataVmlinuxSHA256}); state == stateOK && !force {
		kernelOK = true
	}
	if !kernelOK {
		fmt.Fprintf(stdout, "fetching %s\n", kataKernelName)
		tmp, err := extractMember(archive, kataMembersDir+kataKernelName, stdout)
		if err != nil {
			return err
		}
		if err := installTmp(tmp, kernelPath, kataVmlinuxSHA256, 0o644); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "installed %s\n", kernelPath)
	}

	// The symlink the daemon's -kernel default names.
	linkPath := filepath.Join(kernelDir, kataKernelLink)
	if err := installSymlink(linkPath, kataKernelName, force); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "installed %s\n", linkPath)

	// The carve.
	if state, _, _ := inspect(asset{Path: erofsPath, Pin: kataErofsSHA256}); state == stateOK && !force {
		fmt.Fprintf(stdout, "verified p1.erofs\n")
		return nil
	}
	fmt.Fprintf(stdout, "fetching %s\n", kataDiskImage)
	imgTmp, err := extractMember(archive, kataMembersDir+kataDiskImage, stdout)
	if err != nil {
		return err
	}
	defer os.Remove(imgTmp)
	imgSize, err := fileSize(imgTmp)
	if err != nil {
		return err
	}

	// Report the geometry before carving, so a failure names what was seen.
	table, err := readTableOf(imgTmp, imgSize)
	if err != nil {
		return err
	}
	part, err := firstLinuxPartition(table)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "carving p1.erofs from partition %d (lba %d, %d bytes, %s, type %#02x)\n",
		part.Index+1, part.FirstLBA, part.Length, table.Kind, part.Type)

	if err := carvePartition1(imgTmp, erofsPath); err != nil {
		return err
	}
	if err := verifyInstalledErofs(erofsPath, kataErofsSHA256); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "installed %s\n", erofsPath)
	return nil
}

// ensureArchive makes archivePath exist and hash to want, downloading it from
// url when absent (or when force).
//
// The rules that matter: a mismatched ON-DISK archive is a hard error without
// -force — never a silent re-download — and the download lands on a temp file
// that is verified BEFORE the rename, so a bad fetch leaves the old archive
// and no partial file at the final path. want=="" means no pin exists (TOFU);
// the digest is then printed and the file accepted.
func ensureArchive(path, url, label, want string, force bool, stdout io.Writer) error {
	if _, err := os.Stat(path); err == nil && !force {
		if want == "" {
			got, herr := fileSHA256(path)
			if herr != nil {
				return fmt.Errorf("hash %s: %w", path, herr)
			}
			fmt.Fprintf(stdout, "verified %s (no pin, TOFU sha256=%s)\n", label, got)
			return nil
		}
		ok, verr := verifyFileSHA256(path, want)
		if verr != nil {
			return fmt.Errorf("%s: %w (re-run with -force to replace it)", label, verr)
		}
		if ok {
			fmt.Fprintf(stdout, "verified %s\n", label)
			return nil
		}
	}

	fmt.Fprintf(stdout, "fetching %s\n", label)
	tmp, err := fetchToTemp(url, path, stdout)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			os.Remove(tmp)
		}
	}()

	if want == "" {
		got, herr := fileSHA256(tmp)
		if herr != nil {
			return herr
		}
		fmt.Fprintf(stdout, "%s: no published checksum; pinning TOFU sha256=%s\n", label, got)
	} else if _, verr := verifyFileSHA256(tmp, want); verr != nil {
		return fmt.Errorf("%s: %w", label, verr)
	}
	if err := commitFile(tmp); err != nil {
		return fmt.Errorf("install %s: %w", path, err)
	}
	if err := assetsFS.Rename(tmp, path); err != nil {
		return fmt.Errorf("install %s: %w", path, err)
	}
	committed = true
	if err := assetsFS.SyncDir(filepath.Dir(path)); err != nil {
		return fmt.Errorf("fsync %s: %w", filepath.Dir(path), err)
	}
	fmt.Fprintf(stdout, "installed %s\n", path)
	return nil
}

// assetsFSFuncs is the filesystem seam the installer's two commit points go
// through: the archive rename in ensureArchive, the member rename in installTmp,
// and the link rename in installSymlink.
//
// IT EXISTS FOR THE DURABILITY CLAIM. Each of those is "write temp, fsync, rename,
// fsync the directory"; a unit test cannot lose power, so the only thing it can
// prove is that the syncs happen in that order — and on a real *os.File there is
// nothing to observe. The defaults are the os implementations.
type assetsFSFuncs struct {
	SyncFile func(f *os.File) error
	SyncDir  func(path string) error
	Rename   func(oldpath, newpath string) error
	Chmod    func(name string, mode os.FileMode) error
}

var assetsFS = assetsFSFuncs{
	SyncFile: func(f *os.File) error { return f.Sync() },
	SyncDir:  syncDirReal,
	Rename:   os.Rename,
	Chmod:    os.Chmod,
}

// syncDirReal fsyncs a DIRECTORY, which is what makes the rename durable: the new
// name lives in that directory, and without the sync a power loss can revert the
// rename even though the file's blocks were synced. EINVAL and ENOTSUP are
// ignored: a filesystem that cannot sync a directory loses that durability and
// nothing else, and failing the install there would be worse.
func syncDirReal(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	serr := d.Sync()
	cerr := d.Close()
	if serr != nil && !errors.Is(serr, syscall.EINVAL) && !errors.Is(serr, syscall.ENOTSUP) {
		return serr
	}
	return cerr
}

// commitFile makes the file at path durable and the directory entry that names it:
// the file is fsync'd, then its directory is fsync'd. It is the shared "the bytes
// and the name have landed" step for the three renames in this package.
func commitFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	if err := assetsFS.SyncFile(f); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return assetsFS.SyncDir(filepath.Dir(path))
}

// commitTmpFile fsyncs a temp file BEFORE it is renamed, which is the half that
// makes the rename safe: the name only ever points at data that has reached the
// disk.
func commitTmpFile(tmp string) error {
	f, err := os.OpenFile(tmp, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	serr := assetsFS.SyncFile(f)
	cerr := f.Close()
	if serr != nil {
		return serr
	}
	return cerr
}

// installTmp verifies a temp file against its pin (when one exists), makes it
// durable, and renames it into place. A mismatch removes the temp and refuses, so
// a corrupted extraction never reaches the destination.
func installTmp(tmp, dest, want string, mode os.FileMode) error {
	committed := false
	defer func() {
		if !committed {
			os.Remove(tmp)
		}
	}()
	if want != "" {
		if _, err := verifyFileSHA256(tmp, want); err != nil {
			return err
		}
	}
	if err := assetsFS.Chmod(tmp, mode); err != nil {
		return fmt.Errorf("chmod %s: %w", tmp, err)
	}
	if err := commitTmpFile(tmp); err != nil {
		return fmt.Errorf("fsync %s: %w", tmp, err)
	}
	if err := assetsFS.Rename(tmp, dest); err != nil {
		return fmt.Errorf("install %s: %w", dest, err)
	}
	committed = true
	if err := assetsFS.SyncDir(filepath.Dir(dest)); err != nil {
		return fmt.Errorf("fsync %s: %w", filepath.Dir(dest), err)
	}
	return nil
}

// installSymlink creates linkPath -> target atomically (temp name, then rename)
// or leaves an existing correct link alone. The directory is fsync'd after the
// rename so the new NAME is durable, not only the target it points at.
func installSymlink(linkPath, target string, force bool) error {
	if !force {
		if got, err := os.Readlink(linkPath); err == nil && got == target {
			return nil
		}
	}
	dir := filepath.Dir(linkPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	tmp := filepath.Join(dir, "."+filepath.Base(linkPath)+".link")
	os.Remove(tmp)
	if err := os.Symlink(target, tmp); err != nil {
		return fmt.Errorf("create symlink %s: %w", linkPath, err)
	}
	if err := assetsFS.Rename(tmp, linkPath); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("install symlink %s: %w", linkPath, err)
	}
	if err := assetsFS.SyncDir(dir); err != nil {
		return fmt.Errorf("fsync %s: %w", dir, err)
	}
	return nil
}

// verifyInstalledErofs hashes the installed p1.erofs against its TOFU pin and
// re-reads the superblock magic from it.
func verifyInstalledErofs(path, want string) error {
	if want != "" {
		if _, err := verifyFileSHA256(path, want); err != nil {
			return fmt.Errorf("carved rootfs: %w", err)
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open carved rootfs: %w", err)
	}
	defer f.Close()
	if err := checkErofsMagic(f); err != nil {
		return fmt.Errorf("carved rootfs %s: %w", path, err)
	}
	return nil
}

// --- small file helpers --------------------------------------------------------

// fileSize is os.Stat's Size, with the stat error kept.
func fileSize(path string) (int64, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, fmt.Errorf("stat %s: %w", path, err)
	}
	return fi.Size(), nil
}

// readTableOf opens path and parses its partition table.
func readTableOf(path string, size int64) (partitionTable, error) {
	f, err := os.Open(path)
	if err != nil {
		return partitionTable{}, fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close()
	return readPartitionTable(f, size)
}
