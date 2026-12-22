package tests

// White-box tests for the view store: a pure function over adapter-local data,
// and its behaviour IS the unit under test rather than something a response body
// demonstrates. They test the package from OUTSIDE (package tests under
// views/tests), so what they can see is exactly what a handler can see: a store
// reached through its exported methods.

import (
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/adapters/inbound/daemon/views"
	imageref "aiboxd/internal/shared/image"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestViewStoreIsAdapterLocal: the store holds the wire-only session fields the
// domain deliberately does not carry (decision #1972), and it is safe for
// concurrent use because one HTTP server serves many requests.
func TestViewStoreIsAdapterLocal(t *testing.T) {
	v := views.NewStore()

	const created = 1700000000000
	v.Put("sb-1", views.View{
		Region: "iad1", Timeout: 60000, Cwd: "/vercel/sandbox",
		RequestedAt: created, CreatedAt: created, UpdatedAt: created,
		TeamID: "t", ProjectID: "prj_x", Env: map[string]string{"FOO": "bar"},
	})

	got, ok := v.Get("sb-1")
	if !ok {
		t.Fatal("view for sb-1 is missing after Put")
	}
	if got.Region != "iad1" || got.Timeout != 60000 || got.Cwd != "/vercel/sandbox" {
		t.Errorf("view = %+v, want the values put", got)
	}
	if got.Env["FOO"] != "bar" {
		t.Errorf("env = %v, want FOO=bar recorded", got.Env)
	}
	if _, ok := v.Get("sb-2"); ok {
		t.Error("sb-2 has a view; Get must not invent one")
	}

	// Put must not alias the caller's map: the request body's map is still
	// owned by the caller, so a later mutation must not change what is stored.
	put := views.View{CreatedAt: created, Env: map[string]string{"A": "1"}}
	v.Put("sb-2", put)
	put.Env["A"] = "mutated"
	if got, _ := v.Get("sb-2"); got.Env["A"] != "1" {
		t.Errorf("stored env = %q after the caller mutated its map; the store must copy", got.Env["A"])
	}

	// Get must not hand out the stored map either.
	got, _ = v.Get("sb-1")
	got.Env["FOO"] = "changed"
	if again, _ := v.Get("sb-1"); again.Env["FOO"] != "bar" {
		t.Error("a Get result aliases the stored env map; a caller could mutate the store")
	}

	// Concurrency: the race detector must see no unsynchronised access.
	var wg sync.WaitGroup
	for i := range 64 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id := "c" + string(rune('a'+i%26))
			v.Put(id, views.View{CreatedAt: created})
			_, _ = v.Get(id)
		}()
	}
	wg.Wait()
}

// TestViewStoreIsNotTheDomain: the store is adapter-local and does not
// round-trip a domain value. All returns sequence order, and a sequence number is
// assigned by the store rather than supplied by the caller — which is what makes
// a list response stable without the domain carrying an ordering timestamp.
func TestViewStoreIsNotTheDomain(t *testing.T) {
	v := views.NewStore()
	// Put in an order that is NOT lexical by id, so a store that sorted by key
	// would fail this.
	if seq := v.Put("b", views.View{Region: "second"}); seq != 1 {
		t.Fatalf("first Put returned seq %d, want 1", seq)
	}
	if seq := v.Put("a", views.View{Region: "first"}); seq != 2 {
		t.Fatalf("second Put returned seq %d, want 2", seq)
	}
	all := v.All()
	if len(all) != 2 {
		t.Fatalf("All() returned %d views, want 2", len(all))
	}
	if all[0].SandboxID != "b" || all[1].SandboxID != "a" {
		t.Errorf("All() order = [%s %s], want Put order [b a]", all[0].SandboxID, all[1].SandboxID)
	}
}

// TestImageMapIsTheOnePlaceAManagedNameResolves: the map's own unit behaviour is
// the three refusals a handler would otherwise have to re-derive.
func TestImageMapIsTheOnePlaceAManagedNameResolves(t *testing.T) {
	m, err := views.LoadImageMap("")
	if err != nil {
		t.Fatalf("LoadImageMap(\"\"): %v", err)
	}
	if _, err := m.Resolve(""); err == nil {
		t.Fatal("Resolve(\"\") = nil error; an absent image must be refused by the map too")
	}
	if _, err := m.Resolve("vercel/sandbox/does-not-exist"); err == nil {
		t.Fatal("Resolve(unknown managed name) = nil error")
	} else if code := codeOf(t, err); code != httpx.CodeUnknownImage {
		t.Fatalf("Resolve(unknown) code = %q, want %q", code, httpx.CodeUnknownImage)
	}
}

// sdkDist is the pinned @vercel/sandbox 5.4.0 build, the authority this table
// mirrors. From internal/adapters/inbound/daemon/views/tests it climbs seven levels.
var sdkDist = filepath.Join("..", "..", "..", "..", "..", "..", "..", "conformance", "node_modules", "@vercel", "sandbox", "dist")

// sdkConstants is the file the ManagedImage union is read from.
const sdkConstants = "constants.d.ts"

// imageMapPath is the shipped table, in the package directory above these tests.
var imageMapPath = filepath.Join("..", "imagemap.json")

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
		if strings.HasPrefix(ref, "REFUSE:") {
			if name != "arch" {
				t.Errorf("managed image %q is refused as %q; only arch is an unsupported-architecture image on this host", name, ref)
			}
			continue
		}
		mapped++
		if _, err := imageref.ParseImageRef(ref); err != nil {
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
	if got := m.Images["arch"]; got != "REFUSE:arm64" {
		t.Errorf("table[arch] = %q, want %q (arch is an arm64 image; the table refuses it rather than naming a wrong-architecture target)", got, "REFUSE:arm64")
	}
}

// TestUnknownManagedImageIs400: a vercel/sandbox/ name that is not in the
// table is refused with 400 unknown_image naming the accepted set, rather than
// being passed through as if it were an arbitrary registry ref.
func TestUnknownManagedImageIs400(t *testing.T) {
	m := defaultImageMap(t)
	managed := sdkManagedNames(t)

	_, err := m.Resolve("vercel/sandbox/nope")
	if err == nil {
		t.Fatal("vercel/sandbox/nope was accepted; a miss must not fall back")
	}
	if got := codeOf(t, err); got != httpx.CodeUnknownImage {
		t.Errorf("code = %q, want %q", got, httpx.CodeUnknownImage)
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
		_, err := m.Resolve(image)
		if err == nil {
			t.Errorf("%q was accepted, want %s", image, httpx.CodeUnknownImage)
			continue
		}
		if got := codeOf(t, err); got != httpx.CodeUnknownImage {
			t.Errorf("%q: code = %q, want %q", image, got, httpx.CodeUnknownImage)
		}
	}
}

// TestArchIsRefused: arch is an arm64 image. Booting it on a host that cannot
// run it would fail in the guest or, worse, appear to work while running the
// wrong architecture, so it is refused at create time. The refusal names the
// architecture recorded in the table and the real host architecture, never a
// hardcoded x86_64.
func TestArchIsRefused(t *testing.T) {
	m := defaultImageMap(t)
	for _, image := range []string{"vercel/sandbox/arch", "vercel/sandbox/arch:latest"} {
		_, err := m.Resolve(image)
		if err == nil {
			t.Fatalf("%s was accepted; an arm64 image cannot run on this host", image)
		}
		if got := codeOf(t, err); got != httpx.CodeUnsupportedImageArch {
			t.Errorf("%s: code = %q, want %q", image, got, httpx.CodeUnsupportedImageArch)
		}
		if got := statusOf(t, err); got != 400 {
			t.Errorf("%s: status = %d, want 400", image, got)
		}
		msg := messageOf(t, err)
		if !strings.Contains(msg, "arch") {
			t.Errorf("%s: message %q does not name arch", image, msg)
		}
		if !strings.Contains(msg, "this host is "+runtime.GOARCH) {
			t.Errorf("%s: message %q does not name this host's architecture %q", image, msg, runtime.GOARCH)
		}
		if strings.Contains(msg, "x86_64") {
			t.Errorf("%s: message %q hardcodes x86_64 instead of the real host architecture", image, msg)
		}
	}

	// The decision is a pure function of the table and the host architecture:
	// an arm64 host gets a refusal naming arm64, not x86_64, even though this
	// test binary runs on amd64.
	_, err := m.ResolveForArch("vercel/sandbox/arch", "arm64")
	if err == nil {
		t.Fatal("vercel/sandbox/arch resolved on an arm64 host; the table refuses it")
	}
	if got := codeOf(t, err); got != httpx.CodeUnsupportedImageArch {
		t.Errorf("arm64 host: code = %q, want %q", got, httpx.CodeUnsupportedImageArch)
	}
	if msg := messageOf(t, err); !strings.Contains(msg, "this host is arm64") {
		t.Errorf("arm64 host: message %q does not name the host architecture arm64", msg)
	}

	// The refusal's architecture comes from the table, not from a constant: a
	// table refusing an amd64 image names amd64 on an arm64 host.
	reverse := views.ImageMap{Source: "test", Images: map[string]string{"arch": "REFUSE:amd64"}}
	_, err = reverse.ResolveForArch("vercel/sandbox/arch", "arm64")
	if err == nil {
		t.Fatal("a REFUSE:amd64 table entry resolved on an arm64 host")
	}
	if msg := messageOf(t, err); !strings.Contains(msg, "amd64") || !strings.Contains(msg, "this host is arm64") {
		t.Errorf("REFUSE:amd64 on arm64: message %q does not name both the image architecture and the host architecture", msg)
	}

	// An empty architecture in the configuration is a wiring error, not a
	// silent pass-through: it must not make arch resolve to "".
	broken := views.ImageMap{Source: "test", Images: map[string]string{}}
	for _, name := range sdkManagedNames(t) {
		broken.Images[name] = "alpine:3.20"
	}
	broken.Images["arch"] = ""
	if _, err := broken.Resolve("vercel/sandbox/arch"); err == nil {
		t.Error("an empty target for arch resolved; an unconfigured image must not become a valid ref")
	}
}

// TestImageMapRejectsMalformedRefusal: a refusal entry must name the
// architecture it refuses, so a malformed REFUSE: value fails at load with the
// entry named rather than producing an empty architecture in an error message.
func TestImageMapRejectsMalformedRefusal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "imagemap.json")
	if err := os.WriteFile(path, []byte(`{"note":"test","images":{"arch":"REFUSE:"}}`), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	if _, err := views.LoadImageMap(path); err == nil {
		t.Fatal("LoadImageMap accepted a refusal with no architecture")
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
		got, err := m.Resolve(image)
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
	_, err := m.Resolve("http://alpine:3.20")
	if err == nil {
		t.Fatal("a URL-scheme reference was accepted")
	}
	if code := codeOf(t, err); code != httpx.CodeInvalidImage {
		t.Errorf("code = %q, want %q", code, httpx.CodeInvalidImage)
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
		m := views.ImageMap{Source: "test", Images: map[string]string{"universal": target}}
		if _, err := m.Resolve("vercel/sandbox/universal:latest"); err == nil {
			t.Errorf("table target %q resolved; a mapped ref must still parse as an image reference", target)
		} else if _, ok := err.(*httpx.APIError); ok {
			// A misconfigured target is the operator's mistake, not the
			// caller's: it must not be rendered as a client 400.
			t.Errorf("table target %q produced a client-facing error %v; a bad table is internal", target, err)
		}
	}

	// And the shipped table revalidates: every target re-parses to itself, so
	// what the map returns is what the domain will accept.
	shipped := defaultImageMap(t)
	for name, ref := range shipped.Images {
		if strings.HasPrefix(ref, "REFUSE:") {
			continue
		}
		_, err := imageref.ParseImageRef(ref)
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
	partial := views.ImageMap{Source: "test", Images: map[string]string{"universal": "alpine:3.20"}}
	got, err := partial.Resolve("vercel/sandbox/ubuntu:latest")
	if err == nil {
		t.Fatalf("ubuntu resolved to %q from a one-entry table; the override merged instead of replacing", got)
	}
	if code := codeOf(t, err); code != httpx.CodeUnknownImage {
		t.Errorf("code = %q, want %q", code, httpx.CodeUnknownImage)
	}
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
	var doc views.ImageMapFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("%s is not JSON: %v", imageMapPath, err)
	}
	if !strings.Contains(strings.ToLower(doc.Note), "placeholder") {
		t.Errorf("%s note %q does not label the targets as placeholders", imageMapPath, doc.Note)
	}
	if !strings.Contains(strings.ToLower(doc.Note), "vercel") {
		t.Errorf("%s note %q does not say the name set is Vercel's", imageMapPath, doc.Note)
	}
	if strings.Contains(strings.ToLower(doc.Note), "x86_64") {
		t.Errorf("%s note %q hardcodes x86_64; the table must not assume one host architecture", imageMapPath, doc.Note)
	}
}

// nowMillis is the timestamp source this adapter uses for every wire time,
// asserted here so a second source cannot appear in the handler.
func TestNowMillisIsMilliseconds(t *testing.T) {
	got := views.NowMillis()
	if want := time.Now().UnixMilli(); got < want-1000 || got > want+1000 {
		t.Errorf("views.NowMillis() = %d, want ≈%d (unix milliseconds)", got, want)
	}
}

func codeOf(t *testing.T, err error) string {
	t.Helper()
	var apiErr *httpx.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("error %v is not an *httpx.APIError", err)
	}
	return apiErr.Err.Code
}

func messageOf(t *testing.T, err error) string {
	t.Helper()
	var apiErr *httpx.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("error %v is not an *httpx.APIError", err)
	}
	return apiErr.Err.Message
}

// defaultImageMap loads the shipped table, failing when the pinned SDK is
// absent: the name set it is checked against lives outside the Go module, and
// a test that skips there would pass while proving nothing.
func defaultImageMap(t *testing.T) views.ImageMap {
	t.Helper()
	if _, err := os.Stat(filepath.Join(sdkDist, sdkConstants)); err != nil {
		t.Fatalf("the pinned SDK is required here to read the managed name set (%v); "+
			"run `npm ci` in conformance/ — this test is in the SDK-backed suite", err)
	}
	m, err := views.LoadImageMap("")
	if err != nil {
		t.Fatalf("views.LoadImageMap(the default): %v", err)
	}
	return m
}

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

// statusOf is the status the client would see, via the one mapping in
// httpx.StatusForCode, not a second table in the test.
func statusOf(t *testing.T, err error) int {
	t.Helper()
	return httpx.StatusForCode(codeOf(t, err))
}
