package extract

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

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
//     member under release-v<version>-<arch>/, derived from whatever prefix the
//     archive happens to use) both resolve without hardcoding that prefix.
//  3. Several distinct candidates is an error naming all of them. Picking one
//     would be arbitrary, and which one is picked must never be an accident of
//     member order.
//
// A symlink or hardlink member is not a candidate: its bytes are its target's,
// so the target is what has to be extracted; the caller resolves links first.
func selectMember(members []tar.Header, member string) (*tar.Header, memberMatch, error) {
	want := normalizeMember(member)
	wantBase := filepath.Base(want)

	var byBase []*tar.Header
	for i := range members {
		h := &members[i]
		name := normalizeMember(h.Name)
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

// errNoMember marks "this archive does not hold the wanted name".
var errNoMember = errors.New("no such member")

// maxLinkHops bounds link resolution so a pathological chain cannot spin
// forever even without a cycle.
const maxLinkHops = 64

// linkTargets maps every link member to the normalised archive path its bytes
// come from. A tar hardlink's Linkname is archive-root-relative; a symlink's is
// relative to the member's own directory.
func linkTargets(members []tar.Header) map[string]string {
	links := make(map[string]string, len(members))
	for i := range members {
		h := &members[i]
		name := normalizeMember(h.Name)
		switch h.Typeflag {
		case tar.TypeLink:
			links[name] = normalizeMember(h.Linkname)
		case tar.TypeSymlink:
			links[name] = normalizeMember(filepath.Join(filepath.Dir(name), h.Linkname))
		}
	}
	return links
}

// resolveMember follows archive links iteratively, rejecting cycles and chains
// longer than maxLinkHops with an error wrapping errNoMember.
func resolveMember(member string, links map[string]string) (string, error) {
	cur := normalizeMember(member)
	seen := map[string]bool{}
	for hops := 0; ; hops++ {
		target, ok := links[cur]
		if !ok {
			return cur, nil
		}
		if seen[cur] {
			return "", fmt.Errorf("%w: symlink cycle %s -> %s", errNoMember, cur, target)
		}
		if hops >= maxLinkHops {
			return "", fmt.Errorf("%w: symlink chain exceeds %d hops at %s", errNoMember, maxLinkHops, cur)
		}
		seen[cur] = true
		cur = target
	}
}

// ExtractMember streams one member of a tar archive (optionally zstd or gzip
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
func ExtractMember(archivePath, member string, stdout io.Writer) (string, error) {
	f, err := openArchive(archivePath)
	if err != nil {
		return "", err
	}
	defer f.Close()

	members, err := indexMembers(f)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", archivePath, err)
	}

	resolved, err := resolveMember(member, linkTargets(members))
	if err != nil {
		return "", fmt.Errorf("archive %s has no member %s: %w", archivePath, member, err)
	}
	hdr, match, err := selectMember(members, resolved)
	if err != nil {
		if errors.Is(err, errNoMember) {
			missing := member
			if resolved != normalizeMember(member) {
				missing = resolved
			}
			return "", fmt.Errorf("archive %s has no member %s: %v", archivePath, missing, err)
		}
		return "", fmt.Errorf("archive %s: %w", archivePath, err)
	}
	if resolved != normalizeMember(member) {
		fmt.Fprintf(stdout, "%s resolved to %s (symlink in archive)\n", member, resolved)
	}
	if !hdr.FileInfo().Mode().IsRegular() {
		return "", fmt.Errorf("archive member %s is not a regular file (mode %v)", hdr.Name, hdr.FileInfo().Mode())
	}
	chosen := normalizeMember(hdr.Name)
	if chosen != normalizeMember(resolved) {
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
