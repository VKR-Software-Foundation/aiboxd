package domain

import (
	"fmt"
	"strings"
)

// ImageRef is a parsed OCI image reference: a repository plus either an
// optional tag or an optional digest, never both — carrying both is rejected
// with ErrImageRefTagAndDigest.
//
// The first path component is a registry when it contains '.', contains ':',
// or is exactly "localhost"; the tag is the last ':' after the last '/', so a
// ':' before it is a registry port. Kept as a comparable struct so value
// equality works; all fields are unexported and only ParseImageRef can produce
// a valid one.
type ImageRef struct {
	repository string
	tag        string
	digest     string // full "sha256:<hex>" form
}

// ParseImageRef parses "<repository>[:<tag>][@<digest>]".
//
// Parsing runs from the right, which is how the reference grammar is defined:
// split the digest at '@', then the tag at the last ':' that follows the last
// '/', then the registry at the first '/' if that component looks like a host.
// That order is what makes "localhost:5000/team/app:0.1" a registry port plus
// a tag rather than a port that swallowed the tag.
//
// Repository grammar is the lowercase distribution/reference subset that this
// service actually boots images from: dot/dash/underscore-separated path
// components, an optional first component treated as a registry host (so
// "localhost:5000/alpine" keeps its port). A URL scheme is rejected
// explicitly because "http://alpine:3.20" is the mistake callers make, and a
// parser that merely rejects it would leave the scheme's colon looking like a
// tag separator. A reference carrying both a tag and a digest is rejected
// with ErrImageRefTagAndDigest rather than silently preferring one.
func ParseImageRef(s string) (ImageRef, error) {
	if s == "" {
		return ImageRef{}, fmt.Errorf("%w: empty string", ErrInvalidImageRef)
	}
	if strings.TrimSpace(s) != s {
		return ImageRef{}, fmt.Errorf("%w: %q has surrounding whitespace", ErrInvalidImageRef, s)
	}
	if scheme, rest, ok := splitScheme(s); ok {
		return ImageRef{}, fmt.Errorf("%w: %q uses a URL scheme %q; give a bare reference such as %q", ErrInvalidImageRef, s, scheme, rest)
	}

	name := s
	var ref ImageRef

	// 1. Digest: everything from '@' is the digest.
	if at := strings.IndexByte(s, '@'); at >= 0 {
		if strings.IndexByte(s[at+1:], '@') >= 0 {
			return ImageRef{}, fmt.Errorf("%w: %q has more than one digest separator @", ErrInvalidImageRef, s)
		}
		ref.digest = s[at+1:]
		name = s[:at]
		if err := validateDigest(ref.digest); err != nil {
			return ImageRef{}, err
		}
	}

	// 2. Tag: the last ':' that appears after the last '/'. A ':' before the
	// last '/' belongs to the registry host:port.
	if colon := tagColon(name); colon >= 0 {
		ref.tag = name[colon+1:]
		name = name[:colon]
		if err := validateTag(ref.tag); err != nil {
			return ImageRef{}, err
		}
	}

	if ref.tag != "" && ref.digest != "" {
		return ImageRef{}, fmt.Errorf("%w: %q carries both a tag and a digest; give one or the other", ErrImageRefTagAndDigest, s)
	}

	// 3. Registry: the first component is a registry only if it looks like a
	// host. Otherwise it is a plain path component on the default registry.
	name, err := splitRegistry(name, s)
	if err != nil {
		return ImageRef{}, err
	}

	// 4. What remains is the repository.
	if err := validateRepository(name); err != nil {
		return ImageRef{}, err
	}
	ref.repository = name

	// A colon that was not the tag separator can only be a registry port, so
	// "localhost:5000/app" is a complete reference with no tag. This is
	// deliberate: the port form is the one the reference grammar must parse,
	// and a bare "alpine" (no colon, nothing to boot) is still rejected.
	if ref.tag == "" && ref.digest == "" && !carriesRegistryPort(name) {
		return ImageRef{}, fmt.Errorf("%w: %q has no tag or digest", ErrInvalidImageRef, s)
	}
	return ref, nil
}

// carriesRegistryPort reports that name's only colon is a registry host:port,
// e.g. "localhost:5000" or "localhost:5000/app".
func carriesRegistryPort(name string) bool {
	slash := strings.IndexByte(name, '/')
	if slash < 0 {
		slash = len(name)
	}
	first := name[:slash]
	colon := strings.IndexByte(first, ':')
	if colon < 0 {
		return false
	}
	return validHostPart(first[:colon]) && allDigits(first[colon+1:])
}

// tagColon returns the index of the tag separator in name, or -1 when there is
// no tag.
//
// The tag separator is the last ':' after the last '/': with no '/', every ':'
// is after it, so the last one wins. The one exception is a name that is
// nothing but "host:port" — "localhost:5000" has no path, so its colon is a
// port, not a tag separator.
func tagColon(name string) int {
	slash := strings.LastIndexByte(name, '/')
	colon := strings.LastIndexByte(name, ':')
	if colon <= slash {
		return -1
	}
	if slash < 0 && allDigits(name[colon+1:]) && validHostPart(name[:colon]) {
		return -1
	}
	return colon
}

// splitRegistry validates a leading registry host on name and returns the
// repository, which keeps the host:port prefix intact — "localhost:5000" is
// part of the repository, not a separate parsed field.
//
// The first component is a registry only if it contains '.', contains ':', or
// is exactly "localhost" — Docker's rule. "alpine" and "acme/tools" are path
// components on the default registry, so they are left alone.
func splitRegistry(name, s string) (string, error) {
	slash := strings.IndexByte(name, '/')
	if slash < 0 {
		// No slash: the whole name is the repository. A bare "host:port"
		// is reported by the caller as having no tag or digest.
		return name, nil
	}
	first := name[:slash]
	if !strings.ContainsAny(first, ".:") && first != "localhost" {
		return name, nil
	}
	if colon := strings.IndexByte(first, ':'); colon >= 0 {
		host, port := first[:colon], first[colon+1:]
		if !validHostPart(host) || !allDigits(port) {
			return "", fmt.Errorf("%w: %q has an unparsable registry host:port prefix", ErrInvalidImageRef, s)
		}
	}
	return name, nil
}

// validHostPart reports whether s can be a registry hostname or IPv4 address:
// lowercase letters, digits, '.', '-', '_', ':', '[', ']'. A host that is
// nothing but punctuation ("...", ".") is not a host.
func validHostPart(s string) bool {
	if s == "" {
		return false
	}
	alnum := false
	for j := 0; j < len(s); j++ {
		c := s[j]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			alnum = true
		case c == '.' || c == '-' || c == '_' || c == ':' || c == '[' || c == ']':
		default:
			return false
		}
	}
	return alnum
}

// splitScheme reports a leading "scheme://" prefix.
func splitScheme(s string) (scheme, rest string, ok bool) {
	i := strings.Index(s, "://")
	if i <= 0 {
		return "", "", false
	}
	scheme = s[:i]
	for j := 0; j < len(scheme); j++ {
		c := scheme[j]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '+', c == '-', c == '.':
			if j == 0 && (c >= '0' && c <= '9') {
				return "", "", false
			}
		default:
			return "", "", false
		}
	}
	return scheme, s[i+3:], true
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for j := 0; j < len(s); j++ {
		if s[j] < '0' || s[j] > '9' {
			return false
		}
	}
	return true
}

func validateRepository(name string) error {
	if name == "" {
		return fmt.Errorf("%w: empty repository", ErrInvalidImageRef)
	}
	if strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") || strings.Contains(name, "//") {
		return fmt.Errorf("%w: repository %q has an empty path component", ErrInvalidImageRef, name)
	}
	comps := strings.Split(name, "/")
	for i, comp := range comps {
		host := comp
		if i == 0 {
			// The first component may carry a registry port, e.g.
			// "localhost:5000". The host/port split was already validated
			// by ParseImageRef, so only the host part is checked here.
			host, _, _ = strings.Cut(comp, ":")
		}
		if host == "" {
			return fmt.Errorf("%w: repository %q has an empty path component", ErrInvalidImageRef, name)
		}
		for j := 0; j < len(host); j++ {
			c := host[j]
			switch {
			case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			case c == '.' || c == '_' || c == '-':
			default:
				return fmt.Errorf("%w: repository %q contains %q; repository components are lowercase [a-z0-9._-]", ErrInvalidImageRef, name, string(c))
			}
		}
	}
	return nil
}

func validateTag(tag string) error {
	if tag == "" {
		return fmt.Errorf("%w: empty tag", ErrInvalidImageRef)
	}
	if tag[0] == '.' || tag[0] == '-' {
		return fmt.Errorf("%w: tag %q starts with %q", ErrInvalidImageRef, tag, string(tag[0]))
	}
	for j := 0; j < len(tag); j++ {
		c := tag[j]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '.' || c == '_' || c == '-':
		default:
			return fmt.Errorf("%w: tag %q contains %q", ErrInvalidImageRef, tag, string(c))
		}
	}
	return nil
}

func validateDigest(digest string) error {
	algo, hex, ok := strings.Cut(digest, ":")
	if !ok {
		return fmt.Errorf("%w: digest %q is not <algorithm>:<hex>", ErrInvalidImageRef, digest)
	}
	if algo != "sha256" {
		return fmt.Errorf("%w: digest algorithm %q is not supported (want sha256)", ErrInvalidImageRef, algo)
	}
	if len(hex) != 64 {
		return fmt.Errorf("%w: sha256 digest %q has %d hex characters, want 64", ErrInvalidImageRef, hex, len(hex))
	}
	for j := 0; j < len(hex); j++ {
		c := hex[j]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return fmt.Errorf("%w: digest %q is not lowercase hex", ErrInvalidImageRef, hex)
		}
	}
	return nil
}

func (r ImageRef) Repository() string { return r.repository }

func (r ImageRef) Tag() string { return r.tag }

// Digest returns the digest in "sha256:<hex>" form, or "" when absent.
func (r ImageRef) Digest() string { return r.digest }

func (r ImageRef) HasDigest() bool { return r.digest != "" }

// IsZero reports that the value did not come from ParseImageRef.
func (r ImageRef) IsZero() bool { return r == ImageRef{} }

// Valid reports whether the value came from ParseImageRef.
func (r ImageRef) Valid() bool { return r.repository != "" }

func (r ImageRef) String() string {
	var b strings.Builder
	b.WriteString(r.repository)
	if r.tag != "" {
		b.WriteByte(':')
		b.WriteString(r.tag)
	}
	if r.digest != "" {
		b.WriteByte('@')
		b.WriteString(r.digest)
	}
	return b.String()
}
