package options

import (
	"aiboxd/internal/adapters/inbound/cli/options/assets"
	"aiboxd/internal/adapters/inbound/cli/options/model"
)

// This file is the TEST CONSTRUCTION seam for options: the few setters a test in
// another package needs to state an Options value's inputs directly.
//
// It is not configuration logic and nothing in production calls it: the guard
// TestOptionsTestSeamsAreCalledOnlyByTests in internal/adapters/inbound/cli/tests/options_seam_test.go
// pins that, and TestOptionsTestSeamsHaveTestCallers keeps this set from growing
// dead entries. It exists because a test that asserts `assetsRootForReport`'s
// answer has to construct the state it is asked about ("four paths, no flag"),
// and the alternative — and lower default — would be exporting every field and
// asking every reader to know which of them are inputs and which are resolved.

// assetInput records one of the four asset flags: the value plus the relative default.
type assetInput struct {
	value *model.InputValue
	rel   string
}

// SetBackend overrides the selected backend.
func (o *Options) SetBackend(name string) { o.Options.Backend = name }

// SetAssetsRoot overrides the -assets-dir value.
func (o *Options) SetAssetsRoot(root string) { o.Options.AssetsRoot = root }

// SetAssetPaths overrides the four resolved asset paths.
func (o *Options) SetAssetPaths(firecracker, jailer, kernel, rootfs string) {
	o.Options.ExecPath.Value = firecracker
	o.Options.JailerPath.Value = jailer
	o.Options.KernelPath.Value = kernel
	o.Options.RootFSPath.Value = rootfs
}

// AssetInputs are the four asset inputs, with the source flags the chain recorded.
func (o *Options) AssetInputs() []assetInput {
	in := assets.AssetInputs(&o.Options)
	out := make([]assetInput, len(in))
	for i, a := range in {
		out[i] = assetInput{value: a.Value, rel: a.Rel}
	}
	return out
}

// SetCacheDir overrides the -cache-dir value.
func (o *Options) SetCacheDir(dir string) { o.Options.CacheDir = dir }

// SetNetNSDir overrides the -netns-dir value.
func (o *Options) SetNetNSDir(dir string) { o.Options.NetNSDir = dir }

// SetChrootBase overrides the -chroot-base value.
func (o *Options) SetChrootBase(dir string) { o.Options.ChrootBase = dir }

// SetVMMNoFile overrides both RLIMIT_NOFILE settings.
func (o *Options) SetVMMNoFile(configured, ceiling int) {
	o.Options.VMMNoFile = configured
	o.Options.VMMNoFileCeiling = ceiling
}

// RequireAsset is a required asset path's own existence check.
func RequireAsset(name, path string) error { return assets.RequireAsset(name, path) }

// NewVMIDsFor is VMIDs for a test that needs a specific uid/gid pair without
// setting both flags.
func NewVMIDsFor(uid, gid uint32) VMIDs { return VMIDs{uid: uid, gid: gid} }

// UID and GID expose the pair so a test can assert what was READ from the flags,
// not only what was written to each adapter.
func (v VMIDs) UID() uint32 { return v.uid }

// GID is the group half of the pair.
func (v VMIDs) GID() uint32 { return v.gid }
