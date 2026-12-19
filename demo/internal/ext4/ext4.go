package ext4

import (
	"bytes"
	"fmt"
	"os/exec"
	"strconv"
	"strings"

	"github.com/aiboxd/aiboxd/demo/internal/manifest"
)

// Debugfs runs one debugfs -R command and returns its combined text output.
func Debugfs(image, request string) (string, error) {
	cmd := exec.Command("debugfs", "-R", request, image)
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	err := cmd.Run()
	if err != nil {
		return out.String(), fmt.Errorf("debugfs -R %q %s: %w: %s", request, image, err, strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}

type lsRow struct {
	Inode  uint64
	Mode   uint32
	UID    uint32
	GID    uint32
	Name   string
	IsSelf bool
}

func parseLs(out string) ([]lsRow, error) {
	var rows []lsRow
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || !strings.HasPrefix(line, "/") {
			continue
		}
		f := strings.Split(line, "/")
		if len(f) < 6 {
			return nil, fmt.Errorf("unparseable ls -p line: %q", line)
		}
		inode, err := strconv.ParseUint(f[1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("inode %q in %q: %w", f[1], line, err)
		}
		mode, err := strconv.ParseUint(strings.TrimLeft(f[2], "0"), 8, 32)
		if err != nil && f[2] != "0" && strings.TrimLeft(f[2], "0") != "" {
			return nil, fmt.Errorf("mode %q in %q: %w", f[2], line, err)
		}
		if strings.TrimLeft(f[2], "0") == "" {
			mode = 0
		}
		uid, err := strconv.ParseUint(f[3], 10, 32)
		if err != nil {
			return nil, fmt.Errorf("uid %q in %q: %w", f[3], line, err)
		}
		gid, err := strconv.ParseUint(f[4], 10, 32)
		if err != nil {
			return nil, fmt.Errorf("gid %q in %q: %w", f[4], line, err)
		}
		name := f[5]
		// debugfs prints filler rows for unused directory slots as
		// "/0/000000/0/0//0/" — inode 0 with an empty name.
		if inode == 0 || name == "" {
			continue
		}
		rows = append(rows, lsRow{
			Inode: inode, Mode: uint32(mode), UID: uint32(uid), GID: uint32(gid),
			Name: name, IsSelf: name == "." || name == "..",
		})
	}
	return rows, nil
}

type statInfo struct {
	Mode       uint32
	UID        uint32
	GID        uint32
	Size       int64
	Links      uint64
	Blockcount int64
	FatLink    string
	Xattrs     map[string]string
}

func parseStat(out string) (*statInfo, error) {
	si := &statInfo{Xattrs: map[string]string{}}
	inXattrs := false
	for _, line := range strings.Split(out, "\n") {
		t := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(t, "User:"):
			// "User:  1000   Group:  1000   Project:  0   Size: 2"
			// Keys carry the colon in the token; values follow.
			kv := map[string]string{}
			var key string
			for _, part := range strings.Fields(t) {
				if strings.HasSuffix(part, ":") {
					key = strings.TrimSuffix(part, ":")
					continue
				}
				if key != "" {
					kv[key] = part
					key = ""
				}
			}
			if v, ok := kv["User"]; ok {
				n, err := strconv.ParseUint(v, 10, 32)
				if err != nil {
					return nil, fmt.Errorf("stat user: %w", err)
				}
				si.UID = uint32(n)
			}
			if v, ok := kv["Group"]; ok {
				n, err := strconv.ParseUint(v, 10, 32)
				if err != nil {
					return nil, fmt.Errorf("stat group: %w", err)
				}
				si.GID = uint32(n)
			}
			if v, ok := kv["Size"]; ok {
				n, err := strconv.ParseInt(v, 10, 64)
				if err != nil {
					return nil, fmt.Errorf("stat size: %w", err)
				}
				si.Size = n
			}
		case strings.Contains(t, "Mode:"):
			// The mode lives on the Inode line: "Inode: 2  Type: dir  Mode: 0755 ..."
			i := strings.Index(t, "Mode:")
			f := strings.Fields(t[i:])
			if len(f) >= 2 {
				n, err := strconv.ParseUint(f[1], 8, 32)
				if err != nil {
					return nil, fmt.Errorf("stat mode %q: %w", f[1], err)
				}
				si.Mode = uint32(n)
			}
		case strings.HasPrefix(t, "Links:"):
			f := strings.Fields(t)
			if len(f) >= 2 {
				n, err := strconv.ParseUint(f[1], 10, 64)
				if err != nil {
					return nil, fmt.Errorf("stat links: %w", err)
				}
				si.Links = n
			}
			for i, tok := range f {
				if tok == "Blockcount:" && i+1 < len(f) {
					n, err := strconv.ParseInt(f[i+1], 10, 64)
					if err != nil {
						return nil, fmt.Errorf("stat blockcount: %w", err)
					}
					si.Blockcount = n
				}
			}
		case strings.HasPrefix(t, "Extended attributes:"):
			inXattrs = true
		case inXattrs && strings.HasPrefix(t, "Inode checksum"):
			inXattrs = false
		case inXattrs && strings.Contains(t, "="):
			// "  user.test (3) = \"yes\"" ; name may itself contain dots only.
			eq := strings.Index(t, "=")
			left := strings.TrimSpace(t[:eq])
			if i := strings.LastIndex(left, " ("); i > 0 {
				left = left[:i]
			}
			val := strings.TrimSpace(t[eq+1:])
			val = unquoteDebugfs(val)
			si.Xattrs[left] = val
		case strings.HasPrefix(t, "Fast link dest:"):
			si.FatLink = unquoteDebugfs(strings.TrimSpace(strings.TrimPrefix(t, "Fast link dest:")))
		}
	}
	if si.Mode == 0 {
		return nil, fmt.Errorf("stat output had no Mode line")
	}
	return si, nil
}

// unquoteDebugfs reverses debugfs' rendering of attribute values. Binary
// values come back as space-separated hex ("01 00 00 02 ...") rather than a
// quoted string, so decode that form back to the original bytes.
func unquoteDebugfs(s string) string {
	if b, ok := decodeSpacedHex(s); ok {
		return string(b)
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		s = s[1 : len(s)-1]
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 >= len(s) {
			b.WriteByte(s[i])
			continue
		}
		i++
		switch s[i] {
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		case 'r':
			b.WriteByte('\r')
		case '\\':
			b.WriteByte('\\')
		case '"':
			b.WriteByte('"')
		case '0', '1', '2', '3', '4', '5', '6', '7':
			j := i
			for j < len(s) && j-i < 3 && s[j] >= '0' && s[j] <= '7' {
				j++
			}
			n, err := strconv.ParseUint(s[i:j], 8, 16)
			if err == nil {
				b.WriteByte(byte(n))
				i = j - 1
			} else {
				b.WriteByte(s[i])
			}
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// FromExt4 builds a manifest by reading image without mounting it.
func FromExt4(image string) (*manifest.Manifest, error) {
	m := &manifest.Manifest{}
	type item struct {
		rel   string
		inode uint64
	}
	root, err := Debugfs(image, "stat /")
	if err != nil {
		return nil, err
	}
	rootInfo, err := parseStat(root)
	if err != nil {
		return nil, fmt.Errorf("parse root stat: %w", err)
	}
	m.Add(manifest.Entry{
		Path: "/", Mode: rootInfo.Mode | 0o040000, UID: rootInfo.UID, GID: rootInfo.GID,
		Nlink: rootInfo.Links, Size: rootInfo.Size, Type: "dir",
		Xattrs: mapEntryXattrs(rootInfo, m), Allocated: rootInfo.Blockcount * 512,
	})
	queue := []item{{rel: "/", inode: 2}}
	seen := map[uint64]bool{}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		out, err := Debugfs(image, "ls -p "+cur.rel)
		if err != nil {
			return nil, err
		}
		rows, err := parseLs(out)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", cur.rel, err)
		}
		for _, r := range rows {
			if r.IsSelf {
				continue
			}
			rel := manifest.NormalizePath(cur.rel + "/" + r.Name)
			st, err := Debugfs(image, "stat <"+strconv.FormatUint(r.Inode, 10)+">")
			if err != nil {
				return nil, err
			}
			si, err := parseStat(st)
			if err != nil {
				return nil, fmt.Errorf("parse stat %s: %w", rel, err)
			}
			e := manifest.Entry{
				Path: rel, Mode: r.Mode, UID: si.UID, GID: si.GID,
				Nlink: si.Links, Size: si.Size, Type: manifest.TypeFromMode(r.Mode),
				Xattrs: mapEntryXattrs(si, m), Allocated: si.Blockcount * 512,
			}
			if e.Type == "symlink" {
				if si.FatLink != "" {
					e.LinkTarget = si.FatLink
				} else {
					tgt, err := readSymlink(image, cur.rel, r)
					if err != nil {
						return nil, err
					}
					e.LinkTarget = tgt
				}
			}
			if e.Type == "fifo" || e.Type == "block" || e.Type == "char" || e.Type == "socket" {
				e.Size = 0
				e.Allocated = 0
			}
			m.Add(e)
			if e.Type == "dir" && !seen[r.Inode] {
				seen[r.Inode] = true
				queue = append(queue, item{rel: rel, inode: r.Inode})
			}
		}
	}
	m.Sort()
	return m, nil
}

// decodeSpacedHex parses debugfs' binary rendering, e.g. "01 00 00 02".
func decodeSpacedHex(s string) ([]byte, bool) {
	toks := strings.Fields(s)
	if len(toks) == 0 {
		return nil, false
	}
	out := make([]byte, 0, len(toks))
	for _, t := range toks {
		if len(t) != 2 {
			return nil, false
		}
		n, err := strconv.ParseUint(t, 16, 8)
		if err != nil {
			return nil, false
		}
		out = append(out, byte(n))
	}
	return out, true
}

// readSymlink reads a symlink whose target spills past the inode fast-link area.
// debugfs' "stat" only prints "Fast link dest", so use "cat <path>" on the link.
func readSymlink(image, dir string, r lsRow) (string, error) {
	p := manifest.NormalizePath(dir + "/" + r.Name)
	out, err := Debugfs(image, "cat "+p)
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(out, "\n"), nil
}

func mapEntryXattrs(si *statInfo, m *manifest.Manifest) map[string]string {
	out := map[string]string{}
	for k, v := range si.Xattrs {
		out[k] = printable(v)
	}
	return out
}

func printable(v string) string {
	ok := true
	for i := 0; i < len(v); i++ {
		if v[i] < 0x20 || v[i] > 0x7e {
			ok = false
			break
		}
	}
	if ok {
		return "str:" + v
	}
	return fmt.Sprintf("hex:%x", []byte(v))
}
