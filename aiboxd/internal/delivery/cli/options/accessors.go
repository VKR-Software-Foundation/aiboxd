package options

import "aiboxd/internal/shared/kernel"

// This file is the ACCESSOR SEAM the verb packages read the resolved options
// through. The struct's fields stay unexported so the configuration chain is the
// only writer; a verb answers a question about state through one method here,
// named for the question, and cannot mutate what it reads.
//
// It is deliberately one package: a verb that reached for a field would couple
// itself to the chain's internals, and the chain is the part every verb shares.

// Backend is the selected adapter set: BackendFake or BackendReal.
func (o *Options) Backend() string { return o.backend }

// Image is the guest image the demo `run` launches.
func (o *Options) Image() string { return o.image }

// ChrootBase is the jailed chroot root.
func (o *Options) ChrootBase() string { return o.chrootBase }

// NetNSDir is the directory the daemon's network namespaces live in.
func (o *Options) NetNSDir() string { return o.netNSDir }

// CacheDir is the artifact cache directory.
func (o *Options) CacheDir() string { return o.cacheDir }

// AssetsRoot is the asset root the flags resolved against.
func (o *Options) AssetsRoot() string { return o.assetsRoot }

// MaxSandboxes is the configured capacity, 0 for uncapped.
func (o *Options) MaxSandboxes() int { return o.maxSandboxes }

// VMMNoFile is the configured RLIMIT_NOFILE for the VMM processes.
func (o *Options) VMMNoFile() int { return o.vmmNoFile }

// VMMNoFileCeiling is the ceiling the cross-check derives from.
func (o *Options) VMMNoFileCeiling() int { return o.vmmNoFileCeiling }

// HTTPAddr is the API's listen address, or "" when it is not served.
func (o *Options) HTTPAddr() string { return o.httpAddr.value }

// JailerPath is the resolved jailer binary.
func (o *Options) JailerPath() string { return o.jailerPath.value }

// FirecrackerPath is the resolved firecracker binary.
func (o *Options) FirecrackerPath() string { return o.execPath.value }

// KernelPath is the resolved guest kernel.
func (o *Options) KernelPath() string { return o.kernelPath.value }

// RootFSPath is the resolved guest rootfs image.
func (o *Options) RootFSPath() string { return o.rootFSPath.value }

// ResolvedDNS is the guest nameservers resolved at startup.
func (o *Options) ResolvedDNS() []string { return o.resolvedDNS }

// Policy is the resolved user/group policy for the guest processes.
func (o *Options) Policy() kernel.UserGroupPolicy { return o.policy }

// VMMUID is the uid the VMM processes run as.
func (o *Options) VMMUID() uint { return o.vmmUID }

// VMMGID is the gid the VMM processes run as.
func (o *Options) VMMGID() uint { return o.vmmGID }

// ImageMap is the image-map file the daemon was given, or "".
func (o *Options) ImageMap() string { return o.imageMap }

// ExecLin is the exec line the demo `run` boots, or "".
func (o *Options) ExecLin() string { return o.execLin }

// MemMiB is the demo guest's memory.
func (o *Options) MemMiB() int { return o.memMiB }

// VCPUs is the demo guest's vcpu count.
func (o *Options) VCPUs() int { return o.vcpus }
