package httpapi

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"aiboxd/internal/domain"
)

// imageMapPath is the shipped table, next to the package.
const imageMapPath = "imagemap.json"

// sdkConstants is the pinned SDK's constants.d.ts, the source of the managed
// image name set. It is the union at constants.d.ts:7 and is re-read here so
// the table cannot silently drift from it.
const sdkConstants = "constants.d.ts"

// TestManagedImagesMapToConfiguredRefs: every name in the SDK's ManagedImage
// union that this host can run resolves through the table to the exact
// configured reference, and every value in the table is itself a valid OCI
// reference. arch is excluded because it is deliberately refused, not mapped;
// TestArchIsRefused covers it.
func TestManagedImagesMapToConfiguredRefs(t *testing.T) {
	m := defaultImageMap(t)
	managed := sdkManagedNames(t)

	var mapped int
	for _, name := range managed {
		ref, ok := m.Images[name]
		if !ok {
			t.Fatalf("managed image %q has no table entry; the SDK's union is %v", name, managed)
		}
		if ref == archRefusal {
			if name != "arch" {
				t.Errorf("managed image %q is refused as %q; only arch is a wrong-architecture image on this host", name, archRefusal)
			}
			continue
		}
		mapped++
		if _, err := domain.ParseImageRef(ref); err != nil {
			t.Errorf("table target for %q is %q, which is not a valid image reference: %v", name, ref, err)
		}
	}
	if mapped != len(managed)-1 {
		t.Errorf("table maps %d of %d managed names; want all but arch", mapped, len(managed))
	}

	// The documented starting targets, so a change to the file is deliberate.
	want := map[string]string{
		"universal":   "alpine:3.20",
		"ubuntu":      "ubuntu:24.04",
		"node:22":     "node:22-bookworm-slim",
		"node:24":     "node:24-bookworm-slim",
		"node:26":     "node:26-bookworm-slim",
		"python:3.14": "python:3.14-slim",
	}
	for name, ref := range want {
		if got := m.Images[name]; got != ref {
			t.Errorf("table[%q] = %q, want %q", name, got, ref)
		}
	}
	if got := m.Images["arch"]; got != archRefusal {
		t.Errorf("table[arch] = %q, want %q (this host is x86_64; an arm64 image cannot boot here)", got, archRefusal)
	}
}

// TestUnknownManagedImageIs400: a vercel/sandbox/ name that is not in the
// table is refused with 400 unknown_image naming the accepted set, rather than
// being passed through as if it were an arbitrary registry ref.
func TestUnknownManagedImageIs400(t *testing.T) {
	m := defaultImageMap(t)
	managed := sdkManagedNames(t)

	_, err := m.resolve("vercel/sandbox/nope")
	if err == nil {
		t.Fatal("vercel/sandbox/nope was accepted; a miss must not fall back")
	}
	if got := codeOf(t, err); got != CodeUnknownImage {
		t.Errorf("code = %q, want %q", got, CodeUnknownImage)
	}
	if got := statusOf(t, err); got != 400 {
		t.Errorf("status = %d, want 400", got)
	}
	msg := messageOf(t, err)
	for _, name := range managed {
		if !strings.Contains(msg, name) {
			t.Errorf("message %q does not name the accepted image %q", msg, name)
		}
	}

	// The refusal is on the NAME, not the tag: Vercel itself accepts any tag
	// after a managed name, so a name we do not recognise is unknown whatever
	// tag follows it.
	for _, image := range []string{
		"vercel/sandbox/nope:latest",
		"vercel/sandbox/",
		"vercel/sandbox/Universal",
		"vercel/sandbox/node:20",
	} {
		_, err := m.resolve(image)
		if err == nil {
			t.Errorf("%q was accepted, want %s", image, CodeUnknownImage)
			continue
		}
		if got := codeOf(t, err); got != CodeUnknownImage {
			t.Errorf("%q: code = %q, want %q", image, got, CodeUnknownImage)
		}
	}
}

// TestArchIsRefused: arch is an arm64 image and this host is x86_64. Booting
// it would fail in the guest or, worse, appear to work while running the wrong
// architecture, so it is refused at create time.
func TestArchIsRefused(t *testing.T) {
	m := defaultImageMap(t)
	for _, image := range []string{"vercel/sandbox/arch", "vercel/sandbox/arch:latest"} {
		_, err := m.resolve(image)
		if err == nil {
			t.Fatalf("%s was accepted; an arm64 image cannot run on this host", image)
		}
		if got := codeOf(t, err); got != CodeUnsupportedImageArch {
			t.Errorf("%s: code = %q, want %q", image, got, CodeUnsupportedImageArch)
		}
		if got := statusOf(t, err); got != 400 {
			t.Errorf("%s: status = %d, want 400", image, got)
		}
		if msg := messageOf(t, err); !strings.Contains(msg, "arch") {
			t.Errorf("%s: message %q does not name arch", image, msg)
		}
	}

	// An empty architecture in the configuration is a wiring error, not a
	// silent pass-through: it must not make arch resolve to "".
	broken := imageMap{Source: "test", Images: map[string]string{}}
	for _, name := range sdkManagedNames(t) {
		broken.Images[name] = "alpine:3.20"
	}
	broken.Images["arch"] = ""
	if _, err := broken.resolve("vercel/sandbox/arch"); err == nil {
		t.Error("an empty target for arch resolved; an unconfigured image must not become a valid ref")
	}
}

// TestArbitraryOCIRefPassesThrough: the SDK's SandboxImage is
// `vercel/sandbox/${ManagedImage}` | (string & {}) (sandbox.d.ts:244), so any
// string ParseImageRef accepts is legal and is used verbatim.
func TestArbitraryOCIRefPassesThrough(t *testing.T) {
	m := defaultImageMap(t)
	for _, image := range []string{
		"alpine:3.20",
		"ghcr.io/acme/tool:v1",
		"mirror.example.com/team/app:0.1",
		"registry.example.com/a/b/c@sha256:" + strings.Repeat("a", 64),
		// Not a managed name, so it is passed through, not looked up.
		"vercel/sandbox-extra/universal:latest",
	} {
		got, err := m.resolve(image)
		if err != nil {
			t.Errorf("%q: rejected with %v; arbitrary refs are legal", image, err)
			continue
		}
		if got != image {
			t.Errorf("%q resolved to %q; pass-through must be verbatim", image, got)
		}
	}

	// A bad string is case 3, not a pass-through: the reason ParseImageRef gives
	// is quoted, and the code is invalid_image.
	_, err := m.resolve("http://alpine:3.20")
	if err == nil {
		t.Fatal("a URL-scheme reference was accepted")
	}
	if code := codeOf(t, err); code != CodeInvalidImage {
		t.Errorf("code = %q, want %q", code, CodeInvalidImage)
	}
	if msg := messageOf(t, err); !strings.Contains(msg, "scheme") {
		t.Errorf("message %q does not quote ParseImageRef's reason", msg)
	}
}

// TestMappedRefIsRevalidated: the table is configuration, so a bad target must
// not be a way to inject an invalid reference past ParseImageRef.
func TestMappedRefIsRevalidated(t *testing.T) {
	for _, target := range []string{
		"http://alpine:3.20",
		"Alpine:3.20",
		"alpine",
		" alpine:3.20",
		"alpine:3 .20",
	} {
		m := imageMap{Source: "test", Images: map[string]string{"universal": target}}
		if _, err := m.resolve("vercel/sandbox/universal:latest"); err == nil {
			t.Errorf("table target %q resolved; a mapped ref must still parse as an image reference", target)
		} else if _, ok := err.(*APIError); ok {
			// A misconfigured target is the operator's mistake, not the
			// caller's: it must not be rendered as a client 400.
			t.Errorf("table target %q produced a client-facing error %v; a bad table is internal", target, err)
		}
	}

	// And the shipped table revalidates: every target re-parses to itself, so
	// what the map returns is what the domain will accept.
	shipped := defaultImageMap(t)
	for name, ref := range shipped.Images {
		if ref == archRefusal {
			continue
		}
		_, err := domain.ParseImageRef(ref)
		if err != nil {
			t.Errorf("shipped target for %q (%q) does not parse: %v", name, ref, err)
		}
	}
}

// TestImageMapShipsWithEmbeddedDefault: the compiled-in default is the file
// next to the package, and loading any file must be a full replacement rather
// than a merge, so an override cannot silently inherit an entry it replaced.
func TestImageMapShipsWithEmbeddedDefault(t *testing.T) {
	m := defaultImageMap(t)
	if m.Source != "embedded:imagemap.json" {
		t.Errorf("default source = %q, want the embedded file", m.Source)
	}

	// A file with one name is not "the default plus one": it is the whole
	// table, and every other managed name is then unknown.
	partial := imageMap{Source: "test", Images: map[string]string{"universal": "alpine:3.20"}}
	got, err := partial.resolve("vercel/sandbox/ubuntu:latest")
	if err == nil {
		t.Fatalf("ubuntu resolved to %q from a one-entry table; the override merged instead of replacing", got)
	}
	if code := codeOf(t, err); code != CodeUnknownImage {
		t.Errorf("code = %q, want %q", code, CodeUnknownImage)
	}
}

// --- helpers ---------------------------------------------------------------

// sdkManagedNames reads the ManagedImage union out of the pinned SDK's
// constants.d.ts and returns it. The list is never restated in this package's
// source: if the SDK adds a name, this fails until the table is updated.
func sdkManagedNames(t *testing.T) []string {
	t.Helper()
	src, err := os.ReadFile(filepath.Join(sdkDist, sdkConstants))
	if err != nil {
		if os.IsNotExist(err) {
			// defaultImageMap has already failed the test when node_modules is
			// absent; do not fail twice on the same missing fixture.
			t.Skipf("pinned SDK %s is absent; the managed name set cannot be read", sdkConstants)
		}
		t.Fatalf("read %s: %v", sdkConstants, err)
	}
	re := regexp.MustCompile(`type ManagedImage = ([^;]+);`)
	m := re.FindSubmatch(src)
	if m == nil {
		t.Fatalf("%s has no ManagedImage union to read", sdkConstants)
	}
	var names []string
	for _, quoted := range regexp.MustCompile(`"([^"]*)"`).FindAllStringSubmatch(string(m[1]), -1) {
		names = append(names, quoted[1])
	}
	if len(names) == 0 {
		t.Fatalf("%s declares an empty ManagedImage union", sdkConstants)
	}
	return names
}

// defaultImageMap loads the shipped table, failing when the pinned SDK is
// absent: the name set it is checked against lives outside the Go module, and
// a test that skips there would pass while proving nothing.
func defaultImageMap(t *testing.T) imageMap {
	t.Helper()
	if _, err := os.Stat(filepath.Join(sdkDist, sdkConstants)); err != nil {
		t.Fatalf("the pinned SDK is required here to read the managed name set (%v); "+
			"run `npm ci` in conformance/ — this test is in the SDK-backed suite", err)
	}
	m, err := LoadImageMap("")
	if err != nil {
		t.Fatalf("LoadImageMap(the default): %v", err)
	}
	return m
}

func codeOf(t *testing.T, err error) string {
	t.Helper()
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("error %v is not an *APIError", err)
	}
	return apiErr.Err.Code
}

func messageOf(t *testing.T, err error) string {
	t.Helper()
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("error %v is not an *APIError", err)
	}
	return apiErr.Err.Message
}

// statusOf is the status the client would see, via the one mapping in
// statusForCode, not a second table in the test.
func statusOf(t *testing.T, err error) int {
	t.Helper()
	return statusForCode(codeOf(t, err))
}

// TestImageMapFileIsLabelledAsPlaceholders: the shipped file states, where an
// operator will read it, that the name set is Vercel's and the targets are
// ours. A table of targets that looks authoritative is how someone boots the
// wrong base image believing Vercel chose it.
func TestImageMapFileIsLabelledAsPlaceholders(t *testing.T) {
	raw, err := os.ReadFile(imageMapPath)
	if err != nil {
		t.Fatalf("read %s: %v", imageMapPath, err)
	}
	var doc imageMapFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("%s is not JSON: %v", imageMapPath, err)
	}
	if !strings.Contains(strings.ToLower(doc.Note), "placeholder") {
		t.Errorf("%s note %q does not label the targets as placeholders", imageMapPath, doc.Note)
	}
	if !strings.Contains(strings.ToLower(doc.Note), "vercel") {
		t.Errorf("%s note %q does not say the name set is Vercel's", imageMapPath, doc.Note)
	}
}
