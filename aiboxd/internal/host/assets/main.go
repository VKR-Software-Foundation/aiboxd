// Command assets provisions the VM assets `aiboxd -backend=real` needs,
// from nothing: it downloads the two pinned release archives, verifies them,
// extracts the binaries and the kata kernel, and carves the erofs rootfs out
// of the partitioned disk image the kata archive ships.
//
// The subcommand shape follows the systemd/pacman convention rather than a
// pile of boolean flags, because the questions are different: "is my tree
// usable" (status), "are the bytes right" (verify), "make it so" (fetch), and
// "throw it away" (clean). -dir is global and precedes the subcommand, as
// `git -C <dir>` does.
//
// Exit codes match the daemon's discipline: 0 success, 1 failure, 2 usage.
package assetscmd

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

// Pinned versions and sources. The URLs are the release assets themselves; the
// version is interpolated so a bump is one line and the URL cannot drift from
// the directory it installs into.
const (
	firecrackerVersion = "1.17.0"
	kataVersion        = "4.4.0"

	firecrackerURL = "https://github.com/firecracker-microvm/firecracker/releases/download/v" +
		firecrackerVersion + "/firecracker-v" + firecrackerVersion + "-x86_64.tgz"
	kataURL = "https://github.com/kata-containers/kata-containers/releases/download/" +
		kataVersion + "/kata-static-" + kataVersion + "-amd64.tar.zst"
)

// FirecrackerVersion and KataVersion are the pinned versions, for callers outside
// this package. `aiboxd version` reports them and must agree with the release
// whose SHA these pins are attached to; the accessors exist so that agreement is
// a test rather than a comment.
func FirecrackerVersion() string { return firecrackerVersion }

func KataVersion() string { return kataVersion }

// Firecracker publishes SHA256SUMS alongside the v1.17.0 tarball; these two
// values are that file's entries for the binaries (not for the .tgz, which it
// does not list). Source: release-v1.17.0-x86_64/SHA256SUMS lines 12 and 15,
// confirmed by hashing the installed binaries.
const (
	firecrackerSHA256 = "99ad0f5cd0514a88aad0e9ae8cfdb3cc3b4ab9d190e1194602406c786b5de7a5"
	jailerSHA256      = "65ef226e96f0ceda55ba643f445801ef2cc0ea667ef67cad8ac4f406c9c8434f"
)

// TOFU — TRUST ON FIRST USE, not published.
//
// kata-containers publishes NO checksum file alongside
// kata-static-4.4.0-amd64.tar.zst. The two values below were therefore OBSERVED
// rather than announced: the archive was downloaded once and the observed
// sha256 is pinned here (observed 2026-12-18); the erofs is pinned from the
// image carved out of that archive, which is also what the README's p1.erofs
// is. A lone hash nobody can cross-check is still worth pinning, because it
// catches a corrupted download, a truncated file and a silently changed
// re-release — the failures that actually happen on a re-run. It does NOT
// prove provenance against a compromised upstream. If kata ever publishes a
// SHA256SUMS, replace these and say "published" here.
//
// Measured facts, so a future edit does not have to re-derive them:
//   - archive: 1046924760 bytes
//   - kata-containers.img is a SYMLINK to kata-ubuntu-resolute.image (101711872
//     bytes) inside the archive; the real disk image is the symlink target.
//   - that image is MBR (no GPT), partition 1 is type 0x83 at LBA 6144 for
//     190464 sectors = 97517568 bytes, and that window's 1024th byte is the
//     erofs magic. Its erofs is the carved output.
const (
	kataTarballSHA256 = "ccbc0cbc591089d0c57012b78da64b23ef43e0bac0f869dc7bfebe8588c33986" // TOFU, observed 2026-12-18
	kataErofsSHA256   = "a5bd4c295d83ba3460c1363436131513afcae8a146f90978132a1d9fec5a09b3" // TOFU, observed 2026-12-18
	kataVmlinuxSHA256 = "011100a36d401b7eff9c4ab132bd570c9a4f9bd7a70550d32b0aaa6cb1455027" // TOFU, observed 2026-12-18
)

// Names inside the kata archive. The kernel member is the symlink TARGET: the
// daemon's -kernel default is vmlinux.container, which must be a symlink to
// this name, so both members are extracted.
const (
	kataKernelName = "vmlinux-6.18.62-211"
	kataKernelLink = "vmlinux.container"
	kataDiskImage  = "kata-containers.img"
	kataMembersDir = "opt/kata/share/kata-containers/"
)

// httpUserAgent identifies this tool; GitHub's CDN rejects some default Go
// agents. The timeout bounds a stalled connection so fetch cannot hang.
const (
	httpUserAgent = "aiboxd-assets/" + firecrackerVersion + "+kata/" + kataVersion
	httpTimeout   = 10 * time.Minute
)

// asset is one output file. It is the single description of what fetch
// produces and what verify/status/clean look at, so the three commands cannot
// disagree about the tree.
type asset struct {
	// Name is the short label used in the progress lines.
	Name string
	// Path is the absolute-ish path under -dir.
	Path string
	// URL is where its bytes come from, empty for a carved asset.
	URL string
	// Pin is the expected lowercase sha256, or "" when no hash is pinned.
	Pin string
	// LinkTarget, when non-empty, makes this a symlink to that name in the
	// same directory rather than a regular file.
	LinkTarget string
	// Group is firecracker or kata: the unit of download/extract.
	Group string
}

func (a asset) isSymlink() bool { return a.LinkTarget != "" }

const (
	groupFirecracker = "firecracker"
	groupKata        = "kata"
)

// assetPlan is every output this tool produces, in the order it prints.
//
// The paths are the daemon's defaults verbatim
// (aiboxd/cmd/aiboxd/backend.go:45-48): -firecracker, -jailer, -kernel
// (a symlink) and -rootfs. Changing them here without changing the daemon's
// consts gives a tree `-backend=real` reports as missing.
func assetPlan(dir string) []asset {
	fcRel := filepath.Join("firecracker-1.17", "release-v"+firecrackerVersion+"-x86_64")
	kernelDir := filepath.Join("kata", "root", filepath.FromSlash(kataMembersDir))

	return []asset{
		{
			Name:  "firecracker-v" + firecrackerVersion + "-x86_64",
			Path:  filepath.Join(dir, fcRel, "firecracker-v"+firecrackerVersion+"-x86_64"),
			URL:   firecrackerURL,
			Pin:   firecrackerSHA256,
			Group: groupFirecracker,
		},
		{
			Name:  "jailer-v" + firecrackerVersion + "-x86_64",
			Path:  filepath.Join(dir, fcRel, "jailer-v"+firecrackerVersion+"-x86_64"),
			URL:   firecrackerURL,
			Pin:   jailerSHA256,
			Group: groupFirecracker,
		},
		{
			Name:  kataKernelName,
			Path:  filepath.Join(dir, kernelDir, kataKernelName),
			URL:   kataURL,
			Pin:   kataVmlinuxSHA256,
			Group: groupKata,
		},
		{
			Name:       kataKernelLink,
			Path:       filepath.Join(dir, kernelDir, kataKernelLink),
			URL:        kataURL,
			Pin:        "",
			LinkTarget: kataKernelName,
			Group:      groupKata,
		},
		{
			Name:  "p1.erofs",
			Path:  filepath.Join(dir, "kata", "p1.erofs"),
			URL:   kataURL,
			Pin:   kataErofsSHA256,
			Group: groupKata,
		},
	}
}

// EXIT CODES, the daemon's discipline verbatim: 0 success, 1 the command ran and
// failed, 2 the command line was wrong. A usage error is never 1, so a retry
// policy cannot loop on a typo. They are named here rather than inline so every
// return in this package is one of three words.
const (
	exitOK    = 0
	exitFail  = 1
	exitUsage = 2
)

// assetsDefaultDir is -dir's default: the daemon's own default relative to the
// working directory, so `aiboxd assets fetch` and `aiboxd -backend=real` agree
// about where the tree is when neither is told otherwise.
const assetsDefaultDir = "assets"

// --- status ------------------------------------------------------------------

// cmdStatus prints one line per asset: state, actual hash, pinned hash and
// source. Exit 0 only when every asset is present and correct — this is the
// command that answers "is my tree usable", so a non-zero exit is the answer.
func cmdStatus(dir string, args []string, stdout, stderr io.Writer) int {
	_, help, code := parseAssetsArgs("status", nil, args, stdout, stderr)
	if code >= 0 {
		return code
	}
	if help {
		fmt.Fprint(stdout, assetsVerbUsage("status"))
		return exitOK
	}

	fmt.Fprintf(stdout, "assets: %s\n", dir)
	bad := 0
	for _, a := range assetPlan(dir) {
		state, actual, err := inspect(a)
		if err != nil || state != stateOK {
			bad++
		}
		pin := pinFor(a)
		if pin == "" {
			pin = "(none pinned)"
		}
		source := a.URL
		if source == "" {
			source = "carved from " + kataDiskImage
		}
		fmt.Fprintf(stdout, "  %-8s %s\n", state, a.Name)
		fmt.Fprintf(stdout, "           path:   %s\n", a.Path)
		fmt.Fprintf(stdout, "           actual: %s\n", actual)
		fmt.Fprintf(stdout, "           pinned: %s\n", pin)
		fmt.Fprintf(stdout, "           source: %s\n", source)
		if err != nil {
			fmt.Fprintf(stdout, "           error:  %v\n", err)
		}
	}
	if bad > 0 {
		fmt.Fprintf(stderr, "FAILED: %d of %d assets are missing or do not match their pin\n", bad, len(assetPlan(dir)))
		return 1
	}
	fmt.Fprintf(stdout, "all %d assets present and verified\n", len(assetPlan(dir)))
	return 0
}

// asset state words used by status. They are also the verbs verify prints.
const (
	stateOK           = "ok"
	stateAbsent       = "absent"
	stateMismatch     = "mismatch"
	stateUnverifiable = "unverifiable"
)

// inspect reports an asset's state and its actual digest. A symlink is checked
// by resolving it and comparing the TARGET's name; its bytes are the target's.
func inspect(a asset) (state, actual string, err error) {
	fi, statErr := os.Lstat(a.Path)
	if statErr != nil {
		if os.IsNotExist(statErr) {
			return stateAbsent, "-", nil
		}
		return stateAbsent, "-", statErr
	}

	if a.isSymlink() {
		if fi.Mode()&os.ModeSymlink == 0 {
			return stateMismatch, "-", fmt.Errorf("%s is not a symlink (mode %v), want -> %s", a.Path, fi.Mode(), a.LinkTarget)
		}
		target, rerr := os.Readlink(a.Path)
		if rerr != nil {
			return stateMismatch, "-", rerr
		}
		if target != a.LinkTarget {
			return stateMismatch, "-", fmt.Errorf("symlink points to %q, want %q", target, a.LinkTarget)
		}
		return stateOK, "-> " + target, nil
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return stateMismatch, "-", fmt.Errorf("%s is a symlink, want a regular file", a.Path)
	}

	actual, err = fileSHA256(a.Path)
	if err != nil {
		return stateUnverifiable, "-", err
	}
	pin := pinFor(a)
	if pin == "" {
		// TOFU with no pin: present and hashed, but nothing to compare
		// against. It is not a failure — the tree is usable — but the missing
		// pin is visible in the pinned line.
		return stateOK, actual, nil
	}
	if !strings.EqualFold(actual, pin) {
		return stateMismatch, actual, fmt.Errorf("sha256 mismatch")
	}
	return stateOK, actual, nil
}

// --- verify ------------------------------------------------------------------

// cmdVerify hashes every asset and writes nothing. Exit non-zero on any
// mismatch or absence.
func cmdVerify(dir string, args []string, stdout, stderr io.Writer) int {
	_, help, code := parseAssetsArgs("verify", nil, args, stdout, stderr)
	if code >= 0 {
		return code
	}
	if help {
		fmt.Fprint(stdout, assetsVerbUsage("verify"))
		return exitOK
	}

	bad := 0
	for _, a := range assetPlan(dir) {
		state, actual, err := inspect(a)
		if state != stateOK {
			bad++
			fmt.Fprintf(stdout, "%-10s %s: %v\n", state, a.Path, err)
			continue
		}
		if a.isSymlink() {
			fmt.Fprintf(stdout, "ok         %s %s\n", a.Path, actual)
			continue
		}
		fmt.Fprintf(stdout, "ok         %s %s\n", a.Path, actual)
	}
	if bad > 0 {
		fmt.Fprintf(stderr, "FAILED: %d of %d assets failed verification\n", bad, len(assetPlan(dir)))
		return 1
	}
	fmt.Fprintf(stdout, "all %d assets present and verified\n", len(assetPlan(dir)))
	return 0
}

// --- clean -------------------------------------------------------------------

// cmdClean removes what fetch PRODUCED and keeps the root. It does not touch
// the daemon's operator directories (-chroot-base, -cache-dir): they are not
// assets and are not this tool's to delete.
//
// Two modes, because "throw it away" is two different questions:
//
//   - default: remove the derived outputs only — the five plan paths. The
//     downloaded input archives are KEPT, so the next fetch extracts and
//     carves from identical local bytes instead of re-downloading 1 GiB.
//     This is the useful default: it exercises the pipeline without the network.
//   - -all: also remove the downloaded archives. The next fetch then needs
//     network access.
//
// Every removal is reported as one line with its path, and the summary counts
// what was ACTUALLY on disk (not what the plan expects), so a clean that
// silently left a gigabyte behind cannot report success.
func cmdClean(dir string, args []string, stdout, stderr io.Writer) int {
	fs, help, code := parseAssetsVerb("clean", args, stdout, stderr)
	if code >= 0 {
		return code
	}
	if help {
		fmt.Fprint(stdout, assetsVerbUsage("clean"))
		return exitOK
	}
	// Read AFTER Parse, so -all means what the command line said rather than
	// what the registration defaults to.
	all := fs.Lookup("all").Value.(flag.Getter).Get().(bool)

	// The five derived paths are removed as PATHS, never as whole directories:
	// firecracker-1.17/ also holds the input .tgz, so removing the tree would
	// delete an input and make `-all` indistinguishable from the default.
	removedDerived := removeEach(derivedPaths(dir), stdout, stderr)
	if removedDerived < 0 {
		return 1
	}

	archives := inputArchives(dir)
	removedArchives := 0
	keptArchives := countPresent(archives)
	if all {
		if n := removeEach(archives, stdout, stderr); n < 0 {
			return 1
		} else {
			removedArchives = n
		}
		keptArchives = 0
	}

	// Prune the per-version directories the removals emptied, but never a
	// directory that still holds something (a kept archive, an operator's
	// stray SHA256SUMS). Removing them wholesale is what dropped the archive.
	for _, d := range assetDirs(dir) {
		os.Remove(d)
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintf(stderr, "FAILED: keep %s: %v\n", dir, err)
		return 1
	}
	fmt.Fprintln(stdout, cleanSummary(removedDerived, removedArchives, keptArchives))
	return 0
}

// removeEach removes every existing path and prints one line for each, returning
// how many were printed. A path that does not exist is not reported: clean
// describes what it removed, not what it hoped to remove. -1 is a failure,
// already printed.
func removeEach(paths []string, stdout, stderr io.Writer) int {
	n := 0
	for _, p := range paths {
		if _, err := os.Lstat(p); os.IsNotExist(err) {
			continue
		}
		if err := os.RemoveAll(p); err != nil {
			fmt.Fprintf(stderr, "FAILED: remove %s: %v\n", p, err)
			return -1
		}
		fmt.Fprintf(stdout, "removed %s\n", p)
		n++
	}
	return n
}

// countPresent is how many of paths exist.
func countPresent(paths []string) int {
	n := 0
	for _, p := range paths {
		if _, err := os.Lstat(p); err == nil {
			n++
		}
	}
	return n
}

// cleanSummary is the one-line account of the two modes, with the plural
// handled so the counts read as English.
func cleanSummary(derived, removedArchives, keptArchives int) string {
	s := fmt.Sprintf("removed %d derived %s", derived, plural(derived, "asset", "assets"))
	if keptArchives > 0 {
		return s + fmt.Sprintf("; kept %d input %s (use -all to remove them)",
			keptArchives, plural(keptArchives, "archive", "archives"))
	}
	if removedArchives > 0 {
		return s + fmt.Sprintf(" and %d input %s; the next fetch requires network",
			removedArchives, plural(removedArchives, "archive", "archives"))
	}
	return s
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// assetDirs is the per-version directories clean removes wholesale.
func assetDirs(dir string) []string {
	return []string{
		filepath.Join(dir, "firecracker-1.17"),
		filepath.Join(dir, "kata", "root"),
	}
}

// derivedPaths is the five outputs fetch produces, taken from the plan so clean
// and fetch cannot disagree about the tree.
func derivedPaths(dir string) []string {
	plan := assetPlan(dir)
	paths := make([]string, len(plan))
	for i, a := range plan {
		paths[i] = a.Path
	}
	return paths
}

// inputArchives is the downloaded archives fetch verifies and extracts, in
// fetch order. They are INPUTS, not outputs: clean keeps them unless -all,
// because identical bytes on disk make the next fetch offline.
func inputArchives(dir string) []string {
	return []string{
		filepath.Join(dir, "kata", "kata-static-"+kataVersion+"-amd64.tar.zst"),
		filepath.Join(dir, "firecracker-1.17",
			"firecracker-v"+firecrackerVersion+"-x86_64.tgz"),
	}
}

// --- helpers -----------------------------------------------------------------

// fileSHA256 streams a file through sha256 and returns lowercase hex. The file
// is 100 MiB at most; nothing is buffered whole.
func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// verifyFileSHA256 reports whether path hashes to want, and an error naming
// both values when it does not. It never writes: a caller decides whether a
// mismatch means "re-download because -force" or "fail".
func verifyFileSHA256(path, want string) (bool, error) {
	got, err := fileSHA256(path)
	if err != nil {
		return false, fmt.Errorf("hash %s: %w", path, err)
	}
	if !strings.EqualFold(got, want) {
		return false, fmt.Errorf("%s: sha256 mismatch: expected %s, actual %s", path, want, got)
	}
	return true, nil
}

// --- networking and extraction ------------------------------------------------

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

// memberMatch says how a wanted name was found in an archive. It is carried in
// the error and progress lines so the rule applied is never a guess.
type memberMatch int

const (
	// matchExactPath: an archive member's normalised path is exactly the
	// wanted name.
	matchExactPath memberMatch = iota
	// matchSoleBaseName: no exact path matched, and exactly one member's base
	// name matched — a nested archive, or the flat archive with a bare name.
	matchSoleBaseName
)

func (m memberMatch) String() string {
	switch m {
	case matchExactPath:
		return "exact path match"
	case matchSoleBaseName:
		return "sole base-name match"
	}
	return "unknown"
}

// selectMember picks the archive member the wanted name designates.
//
// The rule, in order:
//
//  1. Exact path: a member whose normalised path equals the wanted name wins.
//     This is the kata lookup (a full opt/kata/share/... path), and it also
//     resolves an ambiguity the operator has disambiguated explicitly.
//  2. Sole base name: otherwise, members whose BASE NAME equals the wanted
//     name's base name are collected. Exactly one is a match — this is what
//     makes a flat archive (name at the root) and the firecracker tgz (every
//     member under release-v1.17.0-x86_64/, derived from whatever prefix the
//     archive happens to use) both resolve without hardcoding that prefix.
//  3. Several distinct candidates is an error naming all of them. Picking one
//     would be arbitrary, and which one is picked must never be an accident of
//     member order.
//
// A symlink or hardlink member is not a candidate: its bytes are its target's,
// so the target is what has to be extracted. links records that redirection.
func selectMember(members []tar.Header, member string, links map[string]string) (*tar.Header, memberMatch, error) {
	want := normalizeMember(member)
	wantBase := filepath.Base(want)

	var byBase []*tar.Header
	resolve := map[string]string{}
	for i := range members {
		h := &members[i]
		name := normalizeMember(h.Name)
		if h.Typeflag == tar.TypeSymlink || h.Typeflag == tar.TypeLink {
			target := normalizeMember(filepath.Join(filepath.Dir(name), h.Linkname))
			resolve[name] = target
			links[name] = target
		}
		if name == want {
			if h.Typeflag == tar.TypeSymlink || h.Typeflag == tar.TypeLink {
				continue // the target's bytes are what matter
			}
			return h, matchExactPath, nil
		}
		if filepath.Base(name) == wantBase && h.Typeflag != tar.TypeSymlink && h.Typeflag != tar.TypeLink {
			byBase = append(byBase, h)
		}
	}
	switch len(byBase) {
	case 1:
		return byBase[0], matchSoleBaseName, nil
	case 0:
		return nil, matchExactPath, errNoMember
	default:
		candidates := make([]string, len(byBase))
		for i, h := range byBase {
			candidates[i] = normalizeMember(h.Name)
		}
		sort.Strings(candidates)
		return nil, matchExactPath, fmt.Errorf("%w: %s is ambiguous, candidates: %s",
			errNoMember, want, strings.Join(candidates, ", "))
	}
}

// errNoMember marks "this archive does not hold the wanted name", so the
// symlink-redirect path can retry a target and only the last attempt is
// reported.
var errNoMember = errors.New("no such member")

// extractMember streams one member of a tar archive (optionally zstd or gzip
// compressed) into a temp file next to archivePath, and returns that temp path.
//
// The archive is streamed TWICE: once to index every member header (name, type,
// symlink target) so selectMember can apply the rule above, and once to copy the
// chosen member's bytes. The kata archive is 1 GiB, so the first pass seeks over
// each regular file rather than reading it, and the second pass stops at the
// chosen member. That is the price of not guessing at member order.
//
// A symlink or hardlink member resolves to its target: kata's archive stores
// kata-containers.img and vmlinux.container as symlinks, so "extract the member"
// has to mean "extract the bytes it designates". The firecracker tgz has no
// symlinks among its wanted members; it goes through the same path.
func extractMember(archivePath, member string, stdout io.Writer) (string, error) {
	f, err := openArchive(archivePath)
	if err != nil {
		return "", err
	}
	defer f.Close()

	members, err := indexMembers(f)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", archivePath, err)
	}

	links := map[string]string{}
	hdr, match, err := selectMember(members, member, links)
	if err != nil {
		if target, ok := links[normalizeMember(member)]; ok && target != normalizeMember(member) {
			out, terr := extractMember(archivePath, target, stdout)
			if terr == nil {
				fmt.Fprintf(stdout, "%s resolved to %s (symlink in archive)\n", member, target)
				return out, nil
			}
			return "", terr
		}
		if errors.Is(err, errNoMember) {
			return "", fmt.Errorf("archive %s has no member %s: %v", archivePath, member, err)
		}
		return "", fmt.Errorf("archive %s: %w", archivePath, err)
	}
	if !hdr.FileInfo().Mode().IsRegular() {
		return "", fmt.Errorf("archive member %s is not a regular file (mode %v)", hdr.Name, hdr.FileInfo().Mode())
	}
	chosen := normalizeMember(hdr.Name)
	if chosen != normalizeMember(member) {
		fmt.Fprintf(stdout, "member %s matched %s (%s)\n", member, chosen, match)
	}

	rc, err := openArchive(archivePath)
	if err != nil {
		return "", err
	}
	defer rc.Close()
	tr := tar.NewReader(rc)
	for {
		h, nerr := tr.Next()
		if errors.Is(nerr, io.EOF) {
			return "", fmt.Errorf("archive %s changed while reading: %s vanished", archivePath, chosen)
		}
		if nerr != nil {
			return "", fmt.Errorf("read %s: %w", archivePath, nerr)
		}
		if normalizeMember(h.Name) == chosen {
			break
		}
	}
	// tr is now positioned at the chosen member's body.

	tmp, err := os.CreateTemp(filepath.Dir(archivePath), "."+filepath.Base(member)+".*")
	if err != nil {
		return "", fmt.Errorf("create temp for %s: %w", member, err)
	}
	n, err := io.Copy(tmp, tr)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp.Name())
		return "", fmt.Errorf("extract %s: %w", member, err)
	}
	fmt.Fprintf(stdout, "extracted %s (%d bytes)\n", member, n)
	return tmp.Name(), nil
}

// indexMembers reads every tar header into memory and skips each regular
// member's bytes with the reader's next-header step, so the index is built
// without materialising the archive: a 1 GiB kata tarball costs headers only.
func indexMembers(r io.Reader) ([]tar.Header, error) {
	tr := tar.NewReader(r)
	var members []tar.Header
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return members, nil
		}
		if err != nil {
			return nil, err
		}
		members = append(members, *hdr)
	}
}

// openArchive returns a reader over the tar stream, choosing the decompressor
// by magic bytes rather than by extension: the pinned archive is zstd today,
// and a mislabelled file must still be read correctly or refused clearly.
func openArchive(path string) (io.ReadCloser, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open archive: %w", err)
	}
	var magic [4]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil {
		f.Close()
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		f.Close()
		return nil, fmt.Errorf("rewind %s: %w", path, err)
	}

	switch {
	case magic[0] == 0x28 && magic[1] == 0xB5 && magic[2] == 0x2F && magic[3] == 0xFD:
		zr, err := zstd.NewReader(f)
		if err != nil {
			f.Close()
			return nil, fmt.Errorf("zstd reader for %s: %w", path, err)
		}
		return &compoundReadCloser{zr: zr, f: f}, nil
	case magic[0] == 0x1F && magic[1] == 0x8B:
		gz, err := gzip.NewReader(f)
		if err != nil {
			f.Close()
			return nil, fmt.Errorf("gzip reader for %s: %w", path, err)
		}
		return &gzipReadCloser{gz: gz, f: f}, nil
	default:
		f.Close()
		return nil, fmt.Errorf("%s is neither zstd nor gzip (magic %x)", path, magic)
	}
}

// compoundReadCloser closes the zstd decoder AND the file it read.
type compoundReadCloser struct {
	zr *zstd.Decoder
	f  *os.File
}

func (c *compoundReadCloser) Read(p []byte) (int, error) { return c.zr.Read(p) }
func (c *compoundReadCloser) Close() error {
	c.zr.Close()
	return c.f.Close()
}

// gzipReadCloser closes the gzip reader AND the file it read.
type gzipReadCloser struct {
	gz *gzip.Reader
	f  *os.File
}

func (c *gzipReadCloser) Read(p []byte) (int, error) { return c.gz.Read(p) }
func (c *gzipReadCloser) Close() error {
	c.gz.Close()
	return c.f.Close()
}

// normalizeMember turns an archive member name into a slash-relative path with
// no leading "./", so "./opt/kata/share/..." and "opt/kata/share/..." compare
// equal.
func normalizeMember(name string) string {
	name = filepath.ToSlash(name)
	for strings.HasPrefix(name, "./") {
		name = strings.TrimPrefix(name, "./")
	}
	return strings.TrimPrefix(name, "/")
}
