package options

// This file is the ASSERTION SEAM for the configuration chain: the values the
// tests below need to compare, asked for by name rather than read off a field.
//
// None of it is configuration logic. Each accessor answers one question that the
// chain's own tests ask, so the tests can state a value's SOURCE and its RAW
// spelling without reaching into an unexported field and without this package
// exporting its whole struct. The guard TestOptionsTestSeamsAreCalledOnlyByTests
// in internal/adapters/inbound/cli/tests/options_seam_test.go pins that no production file calls
// it, and TestOptionsTestSeamsAreDeclaredExactly pins the exported surface.

// AuthTokenValue is the resolved credential's string, or "" when none was
// supplied. It is the string a request carries, and no command ever prints it.
func (o *Options) AuthTokenValue() string { return o.Options.AuthToken.Value }

// GIDPolicyRaw is the -gid-policy spelling as resolved: a uid:gid pair, a name,
// or the domain default's own spelling.
func (o *Options) GIDPolicyRaw() string { return o.Options.GIDPolicy.Raw }

// DNSList is the resolved guest resolvers as one comma-joined string, which is
// what an error message quotes.
func (o *Options) DNSList() string { return o.Options.DNS.String() }

// AssetsDirValue is the resolved asset root, as the four asset paths were made
// absolute against it.
func (o *Options) AssetsDirValue() string { return o.Options.AssetsDir.Value }

// ResolvedAssets maps each asset flag's name to the path the chain resolved for
// it. A default install resolves all four under -assets-dir; one that does not
// says which flag the operator still has to pass.
func (o *Options) ResolvedAssets() map[string]string {
	return map[string]string{
		"jailer":      o.Options.JailerPath.Value,
		"firecracker": o.Options.ExecPath.Value,
		"kernel":      o.Options.KernelPath.Value,
		"rootfs":      o.Options.RootFSPath.Value,
	}
}
