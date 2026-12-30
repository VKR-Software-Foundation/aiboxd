package fetch

import (
	"errors"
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

// MaxArchiveBytes caps a downloaded archive so a mirror cannot fill the disk
// before the checksum rejects it. It sits well above the measured
// 1,046,924,760-byte kata archive. A var rather than a const only so tests can
// shrink it.
var MaxArchiveBytes int64 = 2 << 30

// ErrArchiveTooLarge reports a download that exceeds MaxArchiveBytes.
var ErrArchiveTooLarge = errors.New("archive exceeds download size limit")

// httpClient resolves the HTTP client dependency; nil means a fresh client with
// the provisioning timeout.
func (d Deps) httpClient() *http.Client {
	if d.HTTPClient != nil {
		return d.HTTPClient
	}
	return &http.Client{Timeout: httpTimeout}
}

// FetchFirecrackerGroup downloads the Firecracker tgz, extracts the two
// binaries, verifies each against its published hash and installs them.
func (d Deps) FetchFirecrackerGroup(dir string, force bool, stdout io.Writer) error {
	arch, err := d.arch()
	if err != nil {
		return err
	}
	pins, err := pinsFor(arch)
	if err != nil {
		return err
	}
	fcRel := filepath.Join(dir, FirecrackerDirName(), "release-v"+FirecrackerVersion+"-"+arch.Firecracker)
	archive := filepath.Join(dir, FirecrackerDirName(),
		"firecracker-v"+FirecrackerVersion+"-"+arch.Firecracker+".tgz")

	if err := os.MkdirAll(fcRel, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", fcRel, err)
	}
	want := d.ArchivePin(archive, pins.FirecrackerTarball)
	url := d.ArchiveURL(archive, firecrackerURLFor(arch))
	if err := d.ensureArchive(archive, url, "firecracker tarball", want, force, stdout); err != nil {
		return err
	}

	for _, a := range groupAssets(d.Plan(dir), GroupFirecracker) {
		fmt.Fprintf(stdout, "fetching %s\n", a.Name)
		tmp, err := extract.ExtractMember(archive, a.Name, stdout)
		if err != nil {
			return err
		}
		if err := d.InstallTmp(tmp, a.Path, d.PinFor(a), 0o755); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "installed %s\n", a.Path)
	}
	return nil
}

// FetchFirecrackerGroup is FetchFirecrackerGroup with the production
// dependencies.
func FetchFirecrackerGroup(dir string, force bool, stdout io.Writer) error {
	return Deps{}.FetchFirecrackerGroup(dir, force, stdout)
}

// FetchKataGroup downloads the kata tar.zst, extracts the kernel and its
// symlink, and carves p1.erofs out of the disk image member.
//
// The disk image is extracted to a temp file first: the carve is a random
// access over it, and the archive is a stream. The temp file is removed on
// every path, including failure.
func (d Deps) FetchKataGroup(dir string, force bool, stdout io.Writer) error {
	arch, err := d.arch()
	if err != nil {
		return err
	}
	pins, err := pinsFor(arch)
	if err != nil {
		return err
	}
	archive := filepath.Join(dir, "kata", "kata-static-"+KataVersion+"-"+arch.Kata+".tar.zst")
	kernelDir := filepath.Join(dir, "kata", "root", filepath.FromSlash(KataMembersDir))
	erofsPath := filepath.Join(dir, "kata", "p1.erofs")

	if err := os.MkdirAll(kernelDir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", kernelDir, err)
	}
	wantArchive := d.ArchivePin(archive, pins.KataTarball)
	url := d.ArchiveURL(archive, kataURLFor(arch))
	if err := d.ensureArchive(archive, url, "kata tarball", wantArchive, force, stdout); err != nil {
		return err
	}

	kernelAsset := Asset{Path: kernelPathOf(kernelDir), Pin: pins.KataVmlinux}
	kernelOK := false
	if state, _, _ := d.Inspect(kernelAsset); state == StateOK && !force {
		kernelOK = true
	}
	if !kernelOK {
		fmt.Fprintf(stdout, "fetching %s\n", KataKernelName)
		tmp, err := extract.ExtractMember(archive, KataMembersDir+KataKernelName, stdout)
		if err != nil {
			return err
		}
		if err := d.InstallTmp(tmp, kernelAsset.Path, d.PinFor(kernelAsset), 0o644); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "installed %s\n", kernelAsset.Path)
	}

	// The symlink the daemon's -kernel default names.
	linkPath := filepath.Join(kernelDir, KataKernelLink)
	if err := d.InstallSymlink(linkPath, KataKernelName, force); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "installed %s\n", linkPath)

	// The carve.
	erofsAsset := Asset{Path: erofsPath, Pin: pins.KataErofs}
	if state, _, _ := d.Inspect(erofsAsset); state == StateOK && !force {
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
	if err := verifyInstalledErofs(erofsPath, d.PinFor(erofsAsset)); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "installed %s\n", erofsPath)
	return nil
}

// FetchKataGroup is FetchKataGroup with the production dependencies.
func FetchKataGroup(dir string, force bool, stdout io.Writer) error {
	return Deps{}.FetchKataGroup(dir, force, stdout)
}

func kernelPathOf(kernelDir string) string {
	return filepath.Join(kernelDir, KataKernelName)
}

// ensureArchive makes archivePath exist and hash to want, downloading it from
// url when absent (or when force).
//
// The rules that matter: a mismatched ON-DISK archive is a hard error without
// -force — never a silent re-download — and the download lands on a temp file
// that is verified BEFORE the rename, so a bad fetch leaves the old archive
// and no partial file at the final path. want=="" means no pin exists (TOFU);
// the digest is then printed and the file accepted.
func (d Deps) ensureArchive(path, url, label, want string, force bool, stdout io.Writer) error {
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
	tmp, err := d.fetchToTemp(url, path, stdout)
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
	if err := d.commitFile(tmp); err != nil {
		return fmt.Errorf("install %s: %w", path, err)
	}
	fs := d.fs()
	if err := fs.Rename(tmp, path); err != nil {
		return fmt.Errorf("install %s: %w", path, err)
	}
	committed = true
	if err := fs.SyncDir(filepath.Dir(path)); err != nil {
		return fmt.Errorf("fsync %s: %w", filepath.Dir(path), err)
	}
	fmt.Fprintf(stdout, "installed %s\n", path)
	return nil
}

// fetchToTemp downloads url into a temp file next to dest and returns its path.
// The temp file is the caller's to rename or remove, so a failed download can
// never leave a partial file at dest.
func (d Deps) fetchToTemp(url, dest string, stdout io.Writer) (string, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return "", fmt.Errorf("build request for %s: %w", url, err)
	}
	req.Header.Set("User-Agent", httpUserAgent)

	resp, err := d.httpClient().Do(req)
	if err != nil {
		return "", fmt.Errorf("GET %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GET %s: status %s", url, resp.Status)
	}
	if resp.ContentLength > MaxArchiveBytes {
		return "", fmt.Errorf("%w: %s declares %d bytes, limit %d",
			ErrArchiveTooLarge, url, resp.ContentLength, MaxArchiveBytes)
	}

	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", fmt.Errorf("create %s: %w", filepath.Dir(dest), err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), "."+filepath.Base(dest)+".*")
	if err != nil {
		return "", fmt.Errorf("create temp for %s: %w", dest, err)
	}
	progress := NewProgress(filepath.Base(dest), resp.ContentLength, d.Progress)
	defer progress.Done()
	limit := MaxArchiveBytes
	n, err := io.Copy(tmp, progress.Reader(io.LimitReader(resp.Body, limit+1)))
	if err == nil && n > limit {
		err = fmt.Errorf("%w: %s sent more than %d bytes", ErrArchiveTooLarge, url, limit)
	}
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
