package tests

import (
	"strings"
	"testing"

	"aiboxd/internal/shared/image"
)

func TestParseImageRef(t *testing.T) {
	tests := []struct {
		name       string
		in         string
		wantRepo   string
		wantTag    string
		wantDigest bool
		wantErr    error
	}{
		{name: "registry with tag", in: "docker.io/library/alpine:3.20", wantRepo: "docker.io/library/alpine", wantTag: "3.20"},
		{name: "bare name with tag", in: "alpine:3.20", wantRepo: "alpine", wantTag: "3.20"},
		{name: "nested path with tag", in: "ghcr.io/acme/tools/probe:v1", wantRepo: "ghcr.io/acme/tools/probe", wantTag: "v1"},
		{name: "localhost registry with port", in: "localhost:5000/alpine:3.20", wantRepo: "localhost:5000/alpine", wantTag: "3.20"},
		{name: "digest", in: "alpine@sha256:" + testDigestHex, wantRepo: "alpine", wantDigest: true},
		{name: "registry with digest", in: "docker.io/library/alpine@sha256:" + testDigestHex, wantRepo: "docker.io/library/alpine", wantDigest: true},

		// A tag and a digest are mutually exclusive, so this used to be
		// accepted and is now a named error: see
		// TestParseImageRefRejectsTagAndDigest.
		{name: "tag and digest rejected", in: "alpine:3.20@sha256:" + testDigestHex, wantErr: ErrImageRefTagAndDigest},

		{name: "empty rejected", in: "", wantErr: ErrInvalidImageRef},
		{name: "whitespace only rejected", in: "   ", wantErr: ErrInvalidImageRef},
		{name: "http scheme rejected", in: "http://alpine:3.20", wantErr: ErrInvalidImageRef},
		{name: "https scheme rejected", in: "https://docker.io/library/alpine:3.20", wantErr: ErrInvalidImageRef},
		{name: "oci scheme rejected", in: "oci://alpine:3.20", wantErr: ErrInvalidImageRef},
		{name: "docker scheme rejected", in: "docker://alpine:3.20", wantErr: ErrInvalidImageRef},
		{name: "scheme-like prefix rejected", in: "ftp://alpine:3.20", wantErr: ErrInvalidImageRef},
		{name: "no repository rejected", in: ":3.20", wantErr: ErrInvalidImageRef},
		{name: "no reference at all rejected", in: "alpine", wantErr: ErrInvalidImageRef},
		{name: "empty tag rejected", in: "alpine:", wantErr: ErrInvalidImageRef},
		{name: "uppercase rejected", in: "Alpine:3.20", wantErr: ErrInvalidImageRef},
		{name: "leading slash rejected", in: "/alpine:3.20", wantErr: ErrInvalidImageRef},
		{name: "trailing slash rejected", in: "acme/:3.20", wantErr: ErrInvalidImageRef},
		{name: "double slash rejected", in: "acme//probe:v1", wantErr: ErrInvalidImageRef},
		{name: "space inside rejected", in: "alpine 3.20:latest", wantErr: ErrInvalidImageRef},
		{name: "bad digest algorithm rejected", in: "alpine@sha1:" + testDigestHex, wantErr: ErrInvalidImageRef},
		{name: "short digest rejected", in: "alpine@sha256:abc", wantErr: ErrInvalidImageRef},
		{name: "uppercase digest rejected", in: "alpine@sha256:ABCDEF0123456789ABCDEF0123456789ABCDEF0123456789ABCDEF0123456789", wantErr: ErrInvalidImageRef},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := image.ParseImageRef(tt.in)
			if tt.wantErr != nil {
				if !errIs(err, tt.wantErr) {
					t.Fatalf("ParseImageRef(%q) err = %v, want errors.Is(_, %v)", tt.in, err, tt.wantErr)
				}
				if !got.IsZero() {
					t.Fatalf("got = %+v, want zero value on rejection", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseImageRef(%q) unexpected error: %v", tt.in, err)
			}
			if got.Repository() != tt.wantRepo {
				t.Fatalf("repository = %q, want %q", got.Repository(), tt.wantRepo)
			}
			if got.Tag() != tt.wantTag {
				t.Fatalf("tag = %q, want %q", got.Tag(), tt.wantTag)
			}
			if got.HasDigest() != tt.wantDigest {
				t.Fatalf("HasDigest = %v, want %v", got.HasDigest(), tt.wantDigest)
			}
			if got.String() != tt.in {
				t.Fatalf("String() = %q, want round-trip %q", got.String(), tt.in)
			}
		})
	}
}

func TestParseImageRefSchemeErrorIsClear(t *testing.T) {
	// A scheme prefix is the mistake a caller actually makes, so the message
	// must name the offending scheme rather than just "invalid".
	_, err := image.ParseImageRef("http://alpine:3.20")
	if err == nil {
		t.Fatal("expected error")
	}
	if !errIs(err, ErrInvalidImageRef) {
		t.Fatalf("err = %v, want ErrInvalidImageRef", err)
	}
	msg := err.Error()
	for _, want := range []string{"http", "scheme"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("error %q does not mention %q", msg, want)
		}
	}
}

func TestImageRefZeroValue(t *testing.T) {
	var z image.ImageRef
	if !z.IsZero() {
		t.Fatal("zero ImageRef must be zero")
	}
	if z.Valid() {
		t.Fatal("zero ImageRef must not be valid")
	}
}

// TestParseImageRefAcceptsPortAndTag is the defect this file exists for: a
// self-hosted registry always carries a port, and a port plus a tag is the
// normal form. The colon of the tag is the last one, after the last slash; the
// colon of the port is before the first slash.
func TestParseImageRefAcceptsPortAndTag(t *testing.T) {
	tests := []struct {
		in       string
		wantRepo string
		wantTag  string
	}{
		{in: "localhost:5000/team/app:0.1", wantRepo: "localhost:5000/team/app", wantTag: "0.1"},
		{in: "registry.example.com:443/team/app:1.2.3", wantRepo: "registry.example.com:443/team/app", wantTag: "1.2.3"},
		{in: "127.0.0.1:5000/app:latest", wantRepo: "127.0.0.1:5000/app", wantTag: "latest"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := image.ParseImageRef(tt.in)
			if err != nil {
				t.Fatalf("ParseImageRef(%q) = %v; a port plus a tag is a normal reference", tt.in, err)
			}
			if got.Repository() != tt.wantRepo {
				t.Errorf("repository = %q, want %q", got.Repository(), tt.wantRepo)
			}
			if got.Tag() != tt.wantTag {
				t.Errorf("tag = %q, want %q", got.Tag(), tt.wantTag)
			}
			if got.HasDigest() {
				t.Errorf("digest = %q, want none", got.Digest())
			}
			if got.String() != tt.in {
				t.Errorf("String() = %q, want round-trip %q", got.String(), tt.in)
			}
		})
	}
}
