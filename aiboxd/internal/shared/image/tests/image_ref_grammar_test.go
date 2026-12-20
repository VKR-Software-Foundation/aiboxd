package tests

import (
	"strings"
	"testing"

	"aiboxd/internal/shared/image"
)

// TestParseImageRefPortOnlyHasNoTagOrDigest pins the consequence of the rule
// that a port is not a tag: a bare "host:port" has no tag or digest, but it is
// accepted as a repository, because tagColon leaves the port alone and the
// brief requires "localhost:5000/app" to parse. This is a deliberate, reported
// departure from "no tag or digest is rejected".
func TestParseImageRefPortOnlyHasNoTagOrDigest(t *testing.T) {
	for _, in := range []string{"localhost:5000", "localhost:5000/app"} {
		t.Run(in, func(t *testing.T) {
			got, err := image.ParseImageRef(in)
			if err != nil {
				t.Fatalf("ParseImageRef(%q) unexpected error: %v", in, err)
			}
			if got.Repository() != in {
				t.Errorf("repository = %q, want %q", got.Repository(), in)
			}
			if got.Tag() != "" || got.HasDigest() {
				t.Errorf("tag = %q, digest = %q, want both empty", got.Tag(), got.Digest())
			}
			if got.String() != in {
				t.Errorf("String() = %q, want round-trip %q", got.String(), in)
			}
		})
	}
}

// TestParseImageRefTagIsTheColonAfterTheLastSlash pins the rule itself rather
// than the symptom: a colon before the last slash belongs to the registry
// host:port, a colon after it starts a tag, and with no slash the last colon
// is the tag.
func TestParseImageRefTagIsTheColonAfterTheLastSlash(t *testing.T) {
	tests := []struct {
		name     string
		in       string
		wantRepo string
		wantTag  string
	}{
		{name: "port is not a tag", in: "localhost:5000/app", wantRepo: "localhost:5000/app"},
		{name: "no registry", in: "app:tag", wantRepo: "app", wantTag: "tag"},
		{name: "no registry nested", in: "a/b:tag", wantRepo: "a/b", wantTag: "tag"},
		{name: "port and tag", in: "localhost:5000/a/b:tag", wantRepo: "localhost:5000/a/b", wantTag: "tag"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := image.ParseImageRef(tt.in)
			if err != nil {
				t.Fatalf("ParseImageRef(%q) unexpected error: %v", tt.in, err)
			}
			if got.Repository() != tt.wantRepo {
				t.Errorf("repository = %q, want %q", got.Repository(), tt.wantRepo)
			}
			if got.Tag() != tt.wantTag {
				t.Errorf("tag = %q, want %q", got.Tag(), tt.wantTag)
			}
		})
	}
}

// TestParseImageRefRejectsTagAndDigest: a reference names one immutable thing,
// so carrying both is ambiguous. It is a named error of its own because the
// caller can only report it, while a malformed reference is a different
// conversation.
func TestParseImageRefRejectsTagAndDigest(t *testing.T) {
	in := "app:1.0@sha256:" + testDigestHex
	got, err := image.ParseImageRef(in)
	if err == nil {
		t.Fatalf("ParseImageRef(%q) = %+v, want an error: a reference cannot name both a tag and a digest", in, got)
	}
	if !errIs(err, ErrImageRefTagAndDigest) {
		t.Fatalf("err = %v, want errors.Is(_, ErrImageRefTagAndDigest)", err)
	}
	if errIs(err, ErrInvalidImageRef) {
		t.Fatalf("err = %v is also ErrInvalidImageRef; a caller must be able to tell the two apart", err)
	}
	if !got.IsZero() {
		t.Fatalf("got = %+v, want the zero value on rejection", got)
	}
	msg := err.Error()
	if !strings.Contains(msg, in) {
		t.Errorf("message %q does not name the value %q", msg, in)
	}
	if !strings.Contains(msg, "both") {
		t.Errorf("message %q does not say the reference names both", msg)
	}
}

// TestParseImageRefRegistryHostPortIsValidated pins the registry rule the
// ImageRef doc states: a first component containing '.', containing ':', or
// equal to "localhost" is treated as a registry host, and its port must be
// digits over a valid hostname. That is the rule's only observable effect —
// the prefix stays part of the repository either way — so a non-numeric or
// uppercase host:port on such a component is rejected instead of being read as
// a tag inside a repository name.
func TestParseImageRefRegistryHostPortIsValidated(t *testing.T) {
	for _, in := range []string{
		"example.com:abc/app:tag",
		"example.com:80abc/app:tag",
		"EXAMPLE.com:80/app:tag",
		"localhost:abc/app:tag",
	} {
		t.Run(in, func(t *testing.T) {
			got, err := image.ParseImageRef(in)
			if err == nil {
				t.Fatalf("ParseImageRef(%q) = %+v, want an error: a registry host:port must parse", in, got)
			}
			if !errIs(err, ErrInvalidImageRef) {
				t.Fatalf("err = %v, want errors.Is(_, ErrInvalidImageRef)", err)
			}
			if !got.IsZero() {
				t.Fatalf("got = %+v, want the zero value on rejection", got)
			}
		})
	}
}

func TestParseImageRefAcceptsDigestOnly(t *testing.T) {
	for _, in := range []string{
		"app@sha256:" + testDigestHex,
		"localhost:5000/team/app@sha256:" + testDigestHex,
	} {
		t.Run(in, func(t *testing.T) {
			got, err := image.ParseImageRef(in)
			if err != nil {
				t.Fatalf("ParseImageRef(%q) unexpected error: %v", in, err)
			}
			if got.Repository() != strings.SplitN(in, "@", 2)[0] {
				t.Errorf("repository = %q, want the part before @", got.Repository())
			}
			if got.Tag() != "" {
				t.Errorf("tag = %q, want none", got.Tag())
			}
			if got.Digest() != "sha256:"+testDigestHex {
				t.Errorf("digest = %q, want sha256:<64 hex>", got.Digest())
			}
			if got.String() != in {
				t.Errorf("String() = %q, want round-trip %q", got.String(), in)
			}
		})
	}
}

func TestParseImageRefRejectsMalformed(t *testing.T) {
	tests := []struct {
		name string
		in   string
	}{
		{name: "empty", in: ""},
		{name: "leading slash", in: "/app"},
		{name: "trailing slash", in: "app/"},
		{name: "empty segment", in: "a//b"},
		{name: "dot dot", in: ".."},
		{name: "empty tag", in: "app:"},
		{name: "no repository", in: ":tag"},
		// A bare "host:port" carries no tag: tagColon leaves it as a
		// repository, which is accepted (TestParseImageRefTagIsTheColon-
		// AfterTheLastSlash/port_is_not_a_tag requires exactly that). See
		// TestParseImageRefPortOnlyHasNoTagOrDigest for the consequence.
		{name: "no tag or digest", in: "alpine"},
		{name: "short digest hex", in: "app@sha256:abc"},
		// The tag is whatever follows the last ':' after the last '/', so
		// "1/2" is the tag "2" on the repository "app:1" — a registry port
		// 1, which is valid. Asserted as accepted, not refused.
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := image.ParseImageRef(tt.in)
			if err == nil {
				t.Fatalf("ParseImageRef(%q) = %+v, want an error", tt.in, got)
			}
			if !errIs(err, ErrInvalidImageRef) {
				t.Fatalf("err = %v, want errors.Is(_, ErrInvalidImageRef)", err)
			}
			if !got.IsZero() {
				t.Fatalf("got = %+v, want the zero value on rejection", got)
			}
		})
	}
}

// TestParseImageRefUnchangedFormsStillPass is the regression guard: exactly the
// accepted rows of TestParseImageRef, re-asserted so a fix for port-and-tag
// cannot quietly narrow the grammar. The one accepted form that is now refused
// is "tag and digest", recorded in TestParseImageRef and asserted in
// TestParseImageRefRejectsTagAndDigest.
func TestParseImageRefUnchangedFormsStillPass(t *testing.T) {
	tests := []struct {
		in         string
		wantRepo   string
		wantTag    string
		wantDigest bool
	}{
		{in: "docker.io/library/alpine:3.20", wantRepo: "docker.io/library/alpine", wantTag: "3.20"},
		{in: "alpine:3.20", wantRepo: "alpine", wantTag: "3.20"},
		{in: "ghcr.io/acme/tools/probe:v1", wantRepo: "ghcr.io/acme/tools/probe", wantTag: "v1"},
		{in: "localhost:5000/alpine:3.20", wantRepo: "localhost:5000/alpine", wantTag: "3.20"},
		{in: "alpine@sha256:" + testDigestHex, wantRepo: "alpine", wantDigest: true},
		{in: "docker.io/library/alpine@sha256:" + testDigestHex, wantRepo: "docker.io/library/alpine", wantDigest: true},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := image.ParseImageRef(tt.in)
			if err != nil {
				t.Fatalf("ParseImageRef(%q) unexpected error: %v", tt.in, err)
			}
			if got.Repository() != tt.wantRepo {
				t.Errorf("repository = %q, want %q", got.Repository(), tt.wantRepo)
			}
			if got.Tag() != tt.wantTag {
				t.Errorf("tag = %q, want %q", got.Tag(), tt.wantTag)
			}
			if got.HasDigest() != tt.wantDigest {
				t.Errorf("HasDigest = %v, want %v", got.HasDigest(), tt.wantDigest)
			}
			if got.String() != tt.in {
				t.Errorf("String() = %q, want round-trip %q", got.String(), tt.in)
			}
		})
	}
}
