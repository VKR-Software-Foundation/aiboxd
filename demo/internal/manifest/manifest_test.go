package manifest_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/aiboxd/aiboxd/demo/internal/ext4"
	"github.com/aiboxd/aiboxd/demo/internal/manifest"
)

func TestNormalizePath(t *testing.T) {
	cases := map[string]string{
		"a/b":    "/a/b",
		"/a/b/":  "/a/b",
		"a/b/":   "/a/b",
		"./a/b":  "/a/b",
		"//a//b": "/a/b",
		"/":      "/",
		"a/./b":  "/a/b",
		"a/b/.":  "/a/b",
		"a/b/..": "/a",
	}
	for in, want := range cases {
		if got := manifest.NormalizePath(in); got != want {
			t.Errorf("NormalizePath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCompareIgnoresDirSize(t *testing.T) {
	a := &manifest.Manifest{Entries: []manifest.Entry{
		{Path: "/d", Mode: 0o040755, Type: "dir", Size: 4096},
		{Path: "/d/f", Mode: 0o100644, Type: "file", Size: 3},
	}}
	b := &manifest.Manifest{Entries: []manifest.Entry{
		{Path: "/d", Mode: 0o040755, Type: "dir", Size: 1234},
		{Path: "/d/f", Mode: 0o100644, Type: "file", Size: 3},
	}}
	if d := manifest.Compare(a, b); len(d) != 0 {
		t.Errorf("dir size should be ignored, got diffs: %+v", d)
	}
	b.Entries[1].Size = 4
	d := manifest.Compare(a, b)
	if len(d) != 1 || d[0].Field != "size" {
		t.Errorf("file size change not reported: %+v", d)
	}
}

func TestCompareReportsXattrAndNlink(t *testing.T) {
	a := &manifest.Manifest{Entries: []manifest.Entry{
		{Path: "/f", Mode: 0o100644, Type: "file", Nlink: 2, Xattrs: map[string]string{"user.test": "str:yes"}},
	}}
	b := &manifest.Manifest{Entries: []manifest.Entry{
		{Path: "/f", Mode: 0o100644, Type: "file", Nlink: 1, Xattrs: map[string]string{}},
	}}
	d := manifest.Compare(a, b)
	var sawNlink, sawXattr bool
	for _, x := range d {
		switch {
		case x.Field == "nlink":
			sawNlink = true
		case len(x.Field) > 6 && x.Field[:6] == "xattr:":
			sawXattr = true
		}
	}
	if !sawNlink {
		t.Errorf("nlink difference not reported: %+v", d)
	}
	if !sawXattr {
		t.Errorf("xattr difference not reported: %+v", d)
	}
}

func TestManifestJSONRoundTrip(t *testing.T) {
	m := &manifest.Manifest{Entries: []manifest.Entry{
		{Path: "/f", Mode: 0o100640, UID: 0, GID: 0, Nlink: 1, Size: 5, Type: "file",
			Xattrs: map[string]string{"user.test": "str:yes"}, Allocated: 4096},
	}}
	var buf bytes.Buffer
	if err := m.WriteJSON(&buf); err != nil {
		t.Fatal(err)
	}
	back, err := manifest.ReadJSON(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if len(back.Entries) != 1 || back.Entries[0].Mode != 0o100640 || back.Entries[0].Xattrs["user.test"] != "str:yes" {
		t.Errorf("round trip lost data: %+v", back.Entries)
	}
	var raw map[string]any
	if err := json.Unmarshal(buf.Bytes(), &raw); err != nil {
		t.Fatalf("output is not valid JSON: %v", err)
	}
}

// fixture builds a tree exercising every attribute the manifest design asks to
// preserve.
func fixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Mkdir(filepath.Join(root, "d"), 0o755))
	must(os.WriteFile(filepath.Join(root, "d", "plain"), []byte("hello"), 0o644))
	must(os.WriteFile(filepath.Join(root, "d", "owned"), []byte("x"), 0o640))
	must(os.Chown(filepath.Join(root, "d", "owned"), 0, 0))
	must(os.WriteFile(filepath.Join(root, "d", "h1"), []byte("link"), 0o644))
	must(os.Link(filepath.Join(root, "d", "h1"), filepath.Join(root, "d", "h2")))
	must(os.Symlink("/d/plain", filepath.Join(root, "d", "abs")))
	must(os.Symlink("../d/plain", filepath.Join(root, "d", "rel")))
	if err := setxattr(filepath.Join(root, "d", "plain"), "user.test", "yes"); err != nil {
		t.Skipf("cannot set user xattr (%v); filesystem lacks user_xattr support", err)
	}
	return root
}

// setxattr keeps the test dependency-free on the syscall path.
func setxattr(p, name, value string) error {
	return setxattrRaw(p, name, []byte(value))
}

func TestDirAndExt4ManifestsMatch(t *testing.T) {
	if _, err := exec.LookPath("mke2fs"); err != nil {
		t.Skip("mke2fs not available")
	}
	if _, err := exec.LookPath("debugfs"); err != nil {
		t.Skip("debugfs not available")
	}
	if os.Geteuid() != 0 {
		t.Skip("mke2fs -d preserves the source's ownership; run under `unshare -r` for a meaningful uid/gid comparison")
	}
	root := fixture(t)

	img := filepath.Join(t.TempDir(), "fixture.ext4")
	f, err := os.Create(img)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(16 << 20); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := exec.Command("mke2fs", "-t", "ext4", "-F", "-q", "-m", "0", "-d", root, img).CombinedOutput()
	if err != nil {
		t.Fatalf("mke2fs: %v: %s", err, out)
	}

	fromDir, err := manifest.FromTree(root)
	if err != nil {
		t.Fatalf("FromTree: %v", err)
	}
	fromImg, err := ext4.FromExt4(img)
	if err != nil {
		t.Fatalf("FromExt4: %v", err)
	}

	// debugfs always creates lost+found and cannot see the source mtimes the
	// way stat does; drop entries the source tree does not have.
	src := fromDir.Index()
	filtered := &manifest.Manifest{}
	for _, e := range fromImg.Entries {
		if _, ok := src[e.Path]; ok {
			filtered.Entries = append(filtered.Entries, e)
		}
	}

	diffs := manifest.Compare(fromDir, filtered)
	if len(diffs) != 0 {
		b, _ := json.MarshalIndent(diffs, "", "  ")
		t.Fatalf("%d difference(s) between -dir and -ext4 manifests:\n%s", len(diffs), b)
	}

	var sawXattr, sawHardlink, sawSymlink bool
	for _, e := range filtered.Entries {
		if e.Path == "/d/plain" && e.Xattrs["user.test"] == "str:yes" {
			sawXattr = true
		}
		if e.Path == "/d/h2" && e.Nlink == 2 {
			sawHardlink = true
		}
		if e.Path == "/d/abs" && e.LinkTarget == "/d/plain" {
			sawSymlink = true
		}
	}
	if !sawXattr {
		t.Error("ext4 manifest lost the user.test xattr on /d/plain")
	}
	if !sawHardlink {
		t.Error("ext4 manifest did not report nlink=2 for /d/h2")
	}
	if !sawSymlink {
		t.Error("ext4 manifest did not report the symlink target of /d/abs")
	}
}
