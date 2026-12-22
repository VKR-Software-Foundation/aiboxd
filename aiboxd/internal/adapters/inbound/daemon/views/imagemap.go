package views

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"

	imageref "aiboxd/internal/shared/image"
)

// ImageErrorKind names the refusal class of an ImageError. The image map is a
// pure view over the table, so it names WHAT was refused; the HTTP handler owns
// the wire code and status each kind maps to.
type ImageErrorKind int

const (
	// ImageRequired: the request named no image.
	ImageRequired ImageErrorKind = iota + 1
	// UnknownImage: a managed name that is not in the table.
	UnknownImage
	// UnsupportedImageArch: a managed name mapped to another architecture.
	UnsupportedImageArch
	// InvalidImage: a string ParseImageRef refused.
	InvalidImage
)

// ImageError is a client-facing refusal from the image map. Message is the
// actionable sentence; Kind is what the handler maps to a wire code.
type ImageError struct {
	Kind    ImageErrorKind
	Message string
}

// Error renders the refusal message.
func (e *ImageError) Error() string { return e.Message }

// The image map translates the Vercel-managed image names a client sends into
// OCI references this host boots. Three cases, and no silent fallback:
//
//  1. "vercel/sandbox/<managed>" → table lookup. A miss is 400 unknown_image
//     naming the accepted set. The client asked for a MANAGED image, so booting
//     something else because the name did not match would answer a different
//     question.
//  2. any other string ParseImageRef accepts → passed through verbatim. The
//     SDK's type is
//     SandboxImage = `vercel/sandbox/${ManagedImage}` | (string & {})
//     (sandbox.d.ts:244), so an arbitrary reference is legal.
//  3. anything else → 400 invalid_image quoting ParseImageRef's reason.
//
// The TAG is not part of a managed lookup. Vercel accepts any tag after a
// managed name, and a bare repository name resolves to the latest tag
// (sandbox.d.ts:253-255), so "universal:latest", "universal" and
// "universal@sha256:…" all mean the same base image here.

// managedPrefix is the namespace the SDK's ManagedImage union lives in
// (constants.d.ts:7, sandbox.d.ts:244).
const managedPrefix = "vercel/sandbox/"

// refusalPrefix marks a table value that refuses the name rather than naming an
// OCI reference. The suffix is the architecture the image was built for, so the
// refusal names both architectures without hardcoding either.
//
// A sentinel rather than prose in the table, so a JSON file can express a
// refusal without the table also being a place for text nobody validates. It
// is deliberately not a valid image reference, so it cannot be mistaken for
// one.
const refusalPrefix = "REFUSE:"

// defaultImageMapJSON is the table that ships with the binary, compiled in so a
// deployment needs no data file. -image-map replaces it wholesale.
//
//go:embed imagemap.json
var defaultImageMapJSON []byte

// embeddedSource names the default in ImageMap.Source, so an error says which
// table is in force.
const embeddedSource = "embedded:imagemap.json"

// ImageMapFile is the on-disk and embedded format of the table.
type ImageMapFile struct {
	// Note is documentation carried in the file itself, because the people who
	// edit the targets are the people who must know they are not Vercel's.
	Note string `json:"note"`
	// Images maps a managed name (the value after "vercel/sandbox/") to an OCI
	// reference, or to a refusal sentinel (REFUSE:<architecture>).
	Images map[string]string `json:"images"`
}

// ImageMapSource is the loaded table the binary hands to the server.
//
// It is the table under the name a caller and a composition root use for it; it
// is a value of ImageMap, so nothing outside this package can construct an
// unvalidated one — a caller's value can only come from LoadImageMap.
type ImageMapSource = ImageMap

// ImageMap is the loaded table.
type ImageMap struct {
	// Source is where this table came from: embeddedSource or a file path.
	Source string
	// Images is the validated table, managed name → OCI reference, with a
	// refusal sentinel preserved for the names it applies to.
	Images map[string]string
}

// LoadImageMap reads the table from path, or the compiled-in default when path
// is empty.
//
// An explicit path must exist and parse: a missing override is a startup
// failure, never a silent fall-back to the default, because an operator who
// passed -image-map is asking for THOSE targets and would otherwise boot the
// wrong images without knowing.
//
// Every target is validated here with the same imageref.ParseImageRef the handler
// uses, so a bad table fails at startup naming the entry, rather than at the
// first create as a client-facing 400. A file REPLACES the default; it does not
// merge, so no entry is silently inherited from a table the operator replaced.
func LoadImageMap(path string) (ImageMap, error) {
	raw := defaultImageMapJSON
	source := embeddedSource
	if path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return ImageMap{}, fmt.Errorf("read image map %s: %w", path, err)
		}
		raw, source = b, path
	}

	var doc ImageMapFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		return ImageMap{}, fmt.Errorf("parse image map %s: %w", source, err)
	}
	if len(doc.Images) == 0 {
		return ImageMap{}, fmt.Errorf("image map %s has no images", source)
	}

	m := ImageMap{Source: source, Images: make(map[string]string, len(doc.Images))}
	for name, target := range doc.Images {
		if name == "" || strings.TrimSpace(name) != name {
			return ImageMap{}, fmt.Errorf("image map %s has an empty or padded managed image name %q", source, name)
		}
		if arch, ok := strings.CutPrefix(target, refusalPrefix); ok {
			if arch == "" || strings.TrimSpace(arch) != arch {
				return ImageMap{}, fmt.Errorf("image map %s: %s → %q: refusal must name an architecture", source, name, target)
			}
			m.Images[name] = target
			continue
		}
		if _, err := imageref.ParseImageRef(target); err != nil {
			return ImageMap{}, fmt.Errorf("image map %s: %s → %q: %w", source, name, target, err)
		}
		m.Images[name] = target
	}
	return m, nil
}

// Resolve turns the request's image string into the OCI reference the use case
// boots, or the client-facing error.
//
// The returned reference is one ParseImageRef accepted: either the stored
// target, revalidated here, or the client's own string, validated on the way
// in. The map is configuration, and configuration is not a way to inject a
// reference past the domain.
func (m ImageMap) Resolve(image string) (string, error) {
	return m.ResolveForArch(image, runtime.GOARCH)
}

// ResolveForArch is Resolve for a given host architecture (the GOARCH spelling:
// amd64, arm64). Keeping the host architecture an argument makes the decision a
// pure function of the table and the host rather than of the machine running
// the test.
func (m ImageMap) ResolveForArch(image, hostArch string) (string, error) {
	// The handler enforces that image is present; an empty string reaching
	// here is a programming error, not a client one.
	if image == "" {
		return "", &ImageError{Kind: ImageRequired, Message: "image is required"}
	}

	if name, ok := strings.CutPrefix(image, managedPrefix); ok {
		return m.managed(name, hostArch)
	}

	// A bare managed name is legal too: the SDK documents
	// "vercel/sandbox/universal" and "my-repo" as images (sandbox.d.ts:257-258).
	if base, ok := m.lookup(image); ok {
		return m.managed(base, hostArch)
	}

	ref, err := imageref.ParseImageRef(image)
	if err != nil {
		return "", invalidImage(image, err)
	}
	return ref.String(), nil
}

// managed resolves a name inside the vercel/sandbox/ namespace.
func (m ImageMap) managed(name, hostArch string) (string, error) {
	base, ok := m.lookup(name)
	if !ok {
		return "", &ImageError{Kind: UnknownImage, Message: fmt.Sprintf(
			"unknown image %q: accepted managed images are %s", managedPrefix+name, m.acceptedList())}
	}
	target := m.Images[base]
	if arch, ok := strings.CutPrefix(target, refusalPrefix); ok {
		return "", &ImageError{Kind: UnsupportedImageArch, Message: fmt.Sprintf(
			"image %q is an %s image and this host is %s; use one of %s",
			managedPrefix+base, arch, hostArch, m.acceptedList())}
	}
	if _, err := imageref.ParseImageRef(target); err != nil {
		// Unreachable through LoadImageMap, which validates every target; a
		// hand-built table can reach it, which is why it is checked rather
		// than assumed. A misconfigured target is our fault, so it is not
		// rendered as a client 400.
		return "", fmt.Errorf("image map %s: target for %s is not a valid reference: %w", m.Source, base, err)
	}
	return target, nil
}

// lookup finds the table key a managed name refers to, ignoring a trailing tag
// or digest.
//
// The full string is tried first because managed names contain ':' themselves
// ("node:22"), so cutting at the first colon would look up "node". Only when
// the full name is not a key is a trailing ":tag" or "@digest" stripped and the
// base retried.
func (m ImageMap) lookup(name string) (string, bool) {
	if _, ok := m.Images[name]; ok {
		return name, true
	}
	base := name
	if at := strings.IndexByte(base, '@'); at >= 0 {
		base = base[:at]
	}
	if colon := strings.LastIndexByte(base, ':'); colon >= 0 {
		base = base[:colon]
	}
	if base == "" || base == name {
		return "", false
	}
	if _, ok := m.Images[base]; ok {
		return base, true
	}
	return "", false
}

// acceptedList is the sorted list of table names for an error message. Sorted
// so the same message is produced by the same table every time.
func (m ImageMap) acceptedList() string {
	names := make([]string, 0, len(m.Images))
	for name := range m.Images {
		names = append(names, name)
	}
	slices.Sort(names)
	return strings.Join(names, ", ")
}

// invalidImage renders ParseImageRef's reason as a 400 without losing it: the
// reason is the actionable part ("has no tag or digest"), so the wrapped
// sentinel's prefix is trimmed and the rest quoted verbatim.
func invalidImage(image string, err error) error {
	reason := err.Error()
	if i := strings.Index(reason, ": "); i >= 0 {
		reason = reason[i+2:]
	}
	return &ImageError{Kind: InvalidImage, Message: fmt.Sprintf("invalid image %q: %s", image, reason)}
}
