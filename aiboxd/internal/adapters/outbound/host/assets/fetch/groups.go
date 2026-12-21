package fetch

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"aiboxd/internal/adapters/outbound/host/assets/extract"
	"aiboxd/internal/adapters/outbound/host/assets/partition"
)

// httpUserAgent identifies this tool; GitHub's CDN rejects some default Go
// agents. The timeout bounds a stalled connection so fetch cannot hang.
const (
	httpUserAgent = "aiboxd-assets/" + FirecrackerVersion + "+kata/" + KataVersion
	httpTimeout   = 10 * time.Minute
)

// testSeams holds path-keyed overrides installed only by tests, so seeded
// content and the expected digest come from one source instead of being
// derived from the code under test. A channel token guards both maps without
// importing sync (the provisioning import allow-list excludes it), so a test
// installing or clearing an override cannot race with a concurrent read from
// PinFor, archivePin or archiveURL. Both maps are nil in the real binary.
var testSeams = struct {
	lock     chan struct{}
	pins     map[string]string
	archives map[string]string
}{
	lock: make(chan struct{}, 1),
}

func lockTestSeams()   { testSeams.lock <- struct{}{} }
func unlockTestSeams() { <-testSeams.lock }

// The test* functions below are the seam used by the external tests package
// through //go:linkname. They are unexported so production callers cannot
// override pins or archive URLs.

func testEnablePins() {
	lockTestSeams()
	defer unlockTestSeams()
	testSeams.pins = map[string]string{}
}

func testSetPin(path, pin string) {
	lockTestSeams()
	defer unlockTestSeams()
	if testSeams.pins == nil {
		testSeams.pins = map[string]string{}
	}
	testSeams.pins[path] = pin
}

func testClearPins() {
	lockTestSeams()
	defer unlockTestSeams()
	testSeams.pins = nil
}

func testPinsInstalled() bool {
	lockTestSeams()
	defer unlockTestSeams()
	return testSeams.pins != nil
}

func pinOverride(path string) (string, bool) {
	lockTestSeams()
	defer unlockTestSeams()
	pin, ok := testSeams.pins[path]
	return pin, ok
}

func testSetArchiveURL(path, url string) {
	lockTestSeams()
	defer unlockTestSeams()
	if testSeams.archives == nil {
		testSeams.archives = map[string]string{}
	}
	testSeams.archives[path] = url
}

func testClearArchiveURLs() {
	lockTestSeams()
	defer unlockTestSeams()
	testSeams.archives = nil
}

func archiveURLOverride(path string) (string, bool) {
	lockTestSeams()
	defer unlockTestSeams()
	u, ok := testSeams.archives[path]
	return u, ok
}

// FetchFirecrackerGroup downloads the Firecracker tgz, extracts the two
// binaries, verifies each against its published hash and installs them.
func FetchFirecrackerGroup(dir string, force bool, stdout io.Writer) error {
	arch, err := ArchFor(HostArch)
	if err != nil {
		return err
	}
	fcRel := filepath.Join(dir, "firecracker-1.17", "release-v"+FirecrackerVersion+"-"+arch.Firecracker)
	archive := filepath.Join(dir, "firecracker-1.17",
		"firecracker-v"+FirecrackerVersion+"-"+arch.Firecracker+".tgz")

	if err := os.MkdirAll(fcRel, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", fcRel, err)
	}
	want := archivePin(archive, FirecrackerTarballSHA256)
	url := archiveURL(archive, firecrackerURLFor(arch))
	if err := ensureArchive(archive, url, "firecracker tarball", want, force, stdout); err != nil {
		return err
	}

	for _, a := range groupAssets(Plan(dir), GroupFirecracker) {
		fmt.Fprintf(stdout, "fetching %s\n", a.Name)
		tmp, err := extract.ExtractMember(archive, a.Name, stdout)
		if err != nil {
			return err
		}
		if err := InstallTmp(tmp, a.Path, PinFor(a), 0o755); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "installed %s\n", a.Path)
	}
	return nil
}

// FetchKataGroup downloads the kata tar.zst, extracts the kernel and its
// symlink, and carves p1.erofs out of the disk image member.
//
// The disk image is extracted to a temp file first: the carve is a random
// access over it, and the archive is a stream. The temp file is removed on
// every path, including failure.
func FetchKataGroup(dir string, force bool, stdout io.Writer) error {
	arch, err := ArchFor(HostArch)
	if err != nil {
		return err
	}
	archive := filepath.Join(dir, "kata", "kata-static-"+KataVersion+"-"+arch.Kata+".tar.zst")
	kernelDir := filepath.Join(dir, "kata", "root", filepath.FromSlash(KataMembersDir))
	erofsPath := filepath.Join(dir, "kata", "p1.erofs")

	if err := os.MkdirAll(kernelDir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", kernelDir, err)
	}
	if err := ensureArchive(archive, kataURLFor(arch), "kata tarball", KataTarballSHA256, force, stdout); err != nil {
		return err
	}

	kernelPath := filepath.Join(kernelDir, KataKernelName)
	kernelOK := false
	if state, _, _ := Inspect(Asset{Path: kernelPath, Pin: KataVmlinuxSHA256}); state == StateOK && !force {
		kernelOK = true
	}
	if !kernelOK {
		fmt.Fprintf(stdout, "fetching %s\n", KataKernelName)
		tmp, err := extract.ExtractMember(archive, KataMembersDir+KataKernelName, stdout)
		if err != nil {
			return err
		}
		if err := InstallTmp(tmp, kernelPath, KataVmlinuxSHA256, 0o644); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "installed %s\n", kernelPath)
	}

	// The symlink the daemon's -kernel default names.
	linkPath := filepath.Join(kernelDir, KataKernelLink)
	if err := InstallSymlink(linkPath, KataKernelName, force); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "installed %s\n", linkPath)

	// The carve.
	if state, _, _ := Inspect(Asset{Path: erofsPath, Pin: KataErofsSHA256}); state == StateOK && !force {
		fmt.Fprintf(stdout, "verified p1.erofs\n")
		return nil
	}
	fmt.Fprintf(stdout, "fetching %s\n", KataDiskImage)
	imgTmp, err := extract.ExtractMember(archive, KataMembersDir+KataDiskImage, stdout)
	if err != nil {
		return err
	}
	defer os.Remove(imgTmp)
	imgSize, err := FileSize(imgTmp)
	if err != nil {
		return err
	}

	// Report the geometry before carving, so a failure names what was seen.
	table, err := partition.ReadTableOf(imgTmp, imgSize)
	if err != nil {
		return err
	}
	part, err := partition.FirstLinuxPartition(table)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "carving p1.erofs from partition %d (lba %d, %d bytes, %s, type %#02x)\n",
		part.Index+1, part.FirstLBA, part.Length, table.Kind, part.Type)

	if err := partition.CarvePartition1(imgTmp, erofsPath); err != nil {
		return err
	}
	if err := verifyInstalledErofs(erofsPath, KataErofsSHA256); err != nil {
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
			got, herr := FileSHA256(path)
			if herr != nil {
				return fmt.Errorf("hash %s: %w", path, herr)
			}
			fmt.Fprintf(stdout, "verified %s (no pin, TOFU sha256=%s)\n", label, got)
			return nil
		}
		ok, verr := VerifyFileSHA256(path, want)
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
		got, herr := FileSHA256(tmp)
		if herr != nil {
			return herr
		}
		fmt.Fprintf(stdout, "%s: no published checksum; pinning TOFU sha256=%s\n", label, got)
	} else if _, verr := VerifyFileSHA256(tmp, want); verr != nil {
		return fmt.Errorf("%s: %w", label, verr)
	}
	if err := commitFile(tmp); err != nil {
		return fmt.Errorf("install %s: %w", path, err)
	}
	if err := AssetsFS.Rename(tmp, path); err != nil {
		return fmt.Errorf("install %s: %w", path, err)
	}
	committed = true
	if err := AssetsFS.SyncDir(filepath.Dir(path)); err != nil {
		return fmt.Errorf("fsync %s: %w", filepath.Dir(path), err)
	}
	fmt.Fprintf(stdout, "installed %s\n", path)
	return nil
}

// fetchToTemp downloads url into a temp file next to dest and returns its path.
// The temp file is the caller's to rename or remove, so a failed download can
// never leave a partial file at dest.
func fetchToTemp(url, dest string, stdout io.Writer) (string, error) {
	client := &http.Client{Timeout: httpTimeout}
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return "", fmt.Errorf("build request for %s: %w", url, err)
	}
	req.Header.Set("User-Agent", httpUserAgent)

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("GET %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GET %s: status %s", url, resp.Status)
	}

	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", fmt.Errorf("create %s: %w", filepath.Dir(dest), err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), "."+filepath.Base(dest)+".*")
	if err != nil {
		return "", fmt.Errorf("create temp for %s: %w", dest, err)
	}
	n, err := io.Copy(tmp, resp.Body)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp.Name())
		return "", fmt.Errorf("download %s: %w", url, err)
	}
	fmt.Fprintf(stdout, "fetched %s (%d bytes)\n", url, n)
	return tmp.Name(), nil
}

// verifyInstalledErofs hashes the installed p1.erofs against its TOFU pin and
// re-reads the superblock magic from it.
func verifyInstalledErofs(path, want string) error {
	if want != "" {
		if _, err := VerifyFileSHA256(path, want); err != nil {
			return fmt.Errorf("carved rootfs: %w", err)
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open carved rootfs: %w", err)
	}
	defer f.Close()
	if err := partition.CheckErofsMagic(f); err != nil {
		return fmt.Errorf("carved rootfs %s: %w", path, err)
	}
	return nil
}
