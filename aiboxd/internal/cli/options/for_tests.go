package options

// This file is the TEST CONSTRUCTION seam for options: the few setters a test in
// another package needs to state an Options value's inputs directly.
//
// It is not configuration logic and nothing in production calls it. It exists
// because a test that asserts `assetsRootForReport`'s answer has to construct the
// state it is asked about ("four paths, no flag"), and the alternative — and
// lower default — would be exporting every field and asking every reader to know
// which of them are inputs and which are resolved.

// SetBackend overrides the selected backend.
func (o *Options) SetBackend(name string) { o.backend = name }

// SetAssetsRoot overrides the -assets-dir value.
func (o *Options) SetAssetsRoot(root string) { o.assetsRoot = root }

// SetAssetPaths overrides the four resolved asset paths.
func (o *Options) SetAssetPaths(firecracker, jailer, kernel, rootfs string) {
	o.execPath.value = firecracker
	o.jailerPath.value = jailer
	o.kernelPath.value = kernel
	o.rootFSPath.value = rootfs
}

// AssetInput is one asset flag's value and the source that supplied it, so a test
// can assert what was WRITTEN rather than what was resolved.
type AssetInput = assetInput

// AssetInputs are the four asset inputs, with the source flags the chain recorded.
func (o *Options) AssetInputs() []AssetInput { return o.assetInputs() }

// SetCacheDir overrides the -cache-dir value.
func (o *Options) SetCacheDir(dir string) { o.cacheDir = dir }

// SetNetNSDir overrides the -netns-dir value.
func (o *Options) SetNetNSDir(dir string) { o.netNSDir = dir }

// SetChrootBase overrides the -chroot-base value.
func (o *Options) SetChrootBase(dir string) { o.chrootBase = dir }

// SetMaxSandboxes overrides -max-sandboxes.
func (o *Options) SetMaxSandboxes(n int) { o.maxSandboxes = n }

// SetVMMNoFile overrides both RLIMIT_NOFILE settings.
func (o *Options) SetVMMNoFile(configured, ceiling int) {
	o.vmmNoFile = configured
	o.vmmNoFileCeiling = ceiling
}

// SetImageMap overrides -image-map.
func (o *Options) SetImageMap(path string) { o.imageMap = path }

// SetDNS overrides the guest resolvers.
func (o *Options) SetDNS(servers []string) { o.resolvedDNS = servers }

// RequireAsset is a required asset path's own existence check, so a test can
// assert what the refusal says without going through a whole options value.
func RequireAsset(name, path string) error { return requireAsset(name, path) }

// NewVMIDsFor is VMIDs for a test that needs a specific uid/gid pair without
// setting both flags.
func NewVMIDsFor(uid, gid uint32) VMIDs { return VMIDs{uid: uid, gid: gid} }

// UID and GID expose the pair so a test can assert what was READ from the flags,
// not only what was written to each adapter.
func (v VMIDs) UID() uint32 { return v.uid }

// GID is the group half of the pair.
func (v VMIDs) GID() uint32 { return v.gid }
