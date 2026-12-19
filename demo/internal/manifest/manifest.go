package manifest

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

type Entry struct {
	Path       string            `json:"path"`
	Mode       uint32            `json:"mode"`
	UID        uint32            `json:"uid"`
	GID        uint32            `json:"gid"`
	Nlink      uint64            `json:"nlink"`
	Size       int64             `json:"size"`
	Type       string            `json:"type"`
	LinkTarget string            `json:"link_target,omitempty"`
	Xattrs     map[string]string `json:"xattrs"`
	Allocated  int64             `json:"allocated_blocks"`
}

type Manifest struct {
	Entries []Entry `json:"entries"`
}

func NormalizePath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	p = path.Clean("/" + p)
	if p == "/." {
		p = "/"
	}
	if p != "/" {
		p = strings.TrimSuffix(p, "/")
	}
	return p
}

func (m *Manifest) Add(e Entry) {
	e.Path = NormalizePath(e.Path)
	if e.Xattrs == nil {
		e.Xattrs = map[string]string{}
	}
	if e.Allocated == 0 {
		e.Allocated = e.Size
	}
	m.Entries = append(m.Entries, e)
}

func (m *Manifest) Sort() {
	sort.Slice(m.Entries, func(i, j int) bool { return m.Entries[i].Path < m.Entries[j].Path })
}

func TypeFromMode(mode uint32) string {
	switch mode & 0o170000 {
	case 0o140000:
		return "socket"
	case 0o120000:
		return "symlink"
	case 0o100000:
		return "file"
	case 0o060000:
		return "block"
	case 0o040000:
		return "dir"
	case 0o020000:
		return "char"
	case 0o010000:
		return "fifo"
	}
	return "file"
}

func KindFromMode(mode uint32) string {
	switch mode & 0o170000 {
	case 0o040000:
		return "dir"
	case 0o120000:
		return "symlink"
	}
	return "node"
}

func (m *Manifest) WriteJSON(w io.Writer) error {
	m.Sort()
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(m)
}

func ReadJSON(r io.Reader) (*Manifest, error) {
	var m Manifest
	if err := json.NewDecoder(r).Decode(&m); err != nil {
		return nil, err
	}
	for i := range m.Entries {
		if m.Entries[i].Xattrs == nil {
			m.Entries[i].Xattrs = map[string]string{}
		}
	}
	return &m, nil
}

func ReadJSONFile(p string) (*Manifest, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ReadJSON(f)
}

func (m *Manifest) Index() map[string]Entry {
	out := make(map[string]Entry, len(m.Entries))
	for _, e := range m.Entries {
		out[e.Path] = e
	}
	return out
}

type Diff struct {
	Path   string `json:"path"`
	Field  string `json:"field"`
	A      string `json:"a"`
	B      string `json:"b"`
	Reason string `json:"reason"`
}

func xattrDiff(a, b map[string]string) []Diff {
	var out []Diff
	for k, av := range a {
		if bv, ok := b[k]; !ok {
			out = append(out, Diff{Field: "xattr:" + k, A: av, B: "<absent>", Reason: "xattr missing in b"})
		} else if av != bv {
			out = append(out, Diff{Field: "xattr:" + k, A: av, B: bv, Reason: "xattr differs"})
		}
	}
	for k, bv := range b {
		if _, ok := a[k]; !ok {
			out = append(out, Diff{Field: "xattr:" + k, A: "<absent>", B: bv, Reason: "xattr missing in a"})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Field < out[j].Field })
	return out
}

func placeholder(isDir bool) string {
	if isDir {
		return "<dir>"
	}
	return ""
}

// Compare diffs a against b. Directory sizes are ignored; so is the nlink of
// directories, whose "." / ".." accounting is identical on both sides.
func Compare(a, b *Manifest) []Diff {
	ai, bi := a.Index(), b.Index()
	var out []Diff
	var paths []string
	for p := range ai {
		paths = append(paths, p)
	}
	for p := range bi {
		if _, ok := ai[p]; !ok {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	for _, p := range paths {
		ae, aok := ai[p]
		be, bok := bi[p]
		switch {
		case aok && !bok:
			out = append(out, Diff{Path: p, Field: "presence", A: "present", B: "absent", Reason: "missing in b"})
			continue
		case !aok && bok:
			out = append(out, Diff{Path: p, Field: "presence", A: "absent", B: "present", Reason: "missing in a"})
			continue
		}
		isDir := TypeFromMode(ae.Mode) == "dir"
		add := func(f, av, bv, reason string) {
			out = append(out, Diff{Path: p, Field: f, A: av, B: bv, Reason: reason})
		}
		if ae.Mode != be.Mode {
			add("mode", fmt.Sprintf("%#o", ae.Mode), fmt.Sprintf("%#o", be.Mode), "mode differs")
		}
		if ae.UID != be.UID {
			add("uid", fmt.Sprint(ae.UID), fmt.Sprint(be.UID), "uid differs")
		}
		if ae.GID != be.GID {
			add("gid", fmt.Sprint(ae.GID), fmt.Sprint(be.GID), "gid differs")
		}
		if ae.Type != be.Type {
			add("type", ae.Type, be.Type, "type differs")
		}
		if ae.LinkTarget != be.LinkTarget {
			add("link_target", ae.LinkTarget, be.LinkTarget, "link target differs")
		}
		if ae.Size != be.Size && !isDir {
			add("size", fmt.Sprint(ae.Size), fmt.Sprint(be.Size), "size differs")
		}
		if ae.Nlink != be.Nlink && ae.Type == "file" && be.Type == "file" {
			add("nlink", fmt.Sprint(ae.Nlink), fmt.Sprint(be.Nlink), "hardlink count differs")
		}
		for _, d := range xattrDiff(ae.Xattrs, be.Xattrs) {
			d.Path = p
			out = append(out, d)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Path != out[j].Path {
			return out[i].Path < out[j].Path
		}
		return out[i].Field < out[j].Field
	})
	return out
}

func joinUnder(root, name string) string {
	return filepath.Join(root, name)
}
