# Security Policy

## Supported versions

This project is still pre-1.0 (current version `0.1.2`). `v0.1.0` was the first
tagged release, `v0.1.1` came after it, and `v0.1.2` is the current one. Only the
newest tag is supported: releases before it are not patched, and no backports are
promised. Security fixes land on the `public` branch and in the next tagged
release. If you depend on a specific commit, say which one when you report.

## Reporting a vulnerability

**Please do not open a public issue for a security problem.**

Use either of these channels:

1. **Private security advisory** — on the repository's host, open a *private*
   security advisory: repository → **Security** → **Advisories** → **New
   Advisory**. This creates a private thread visible only to you and the
   maintainers.
2. **Private contact with a maintainer** — if advisories are unavailable on the
   instance you are using, contact a maintainer through the contact details on
   their repository profile (the owner or maintainer of this repository, as
   listed there). Do not guess an email address; use what the profile states.

There is no dedicated security email address, and this file deliberately does
not invent one. If that changes, it will be added here first.

### What to include

- The affected commit or version (`git rev-parse HEAD`).
- Which backend is involved: `-backend=fake` runs no guest, `-backend=real`
  runs a Firecracker microVM and is the security-relevant one.
- A minimal reproduction, or the exact request/response if it is an API issue.
- The impact you believe it has, and whether you exploited it beyond proving
  it exists.

### What to expect

- Acknowledgement of the report.
- An assessment of whether it is a vulnerability, with reasoning.
- A fix, or an explanation of why the behaviour is intended, before any public
  disclosure. Please give the maintainers a reasonable window to ship a fix.

## Scope

In scope:

- The `aiboxd` daemon and its HTTP API (authentication, authorization, session
  handling, file routes such as `fs/write`, `fs/read`, `fs/mkdir`).
- The Firecracker / jailer / network-namespace adapters and the isolation
  boundary between the host and a sandbox.
- Command execution inside a sandbox escaping its container or VM.
- Path handling that lets a request reach outside its sandbox root.

Generally out of scope:

- The `-backend=fake` backend, which runs no guest and exists to make the
  conformance suite reproducible on any host.
- Denial of service through resource exhaustion against a daemon you already
  control (it is designed to run sandboxes you asked for).
- Issues in the vendored kata gRPC bindings that are reproducible only by
  modifying the generated files.
- Vulnerabilities in third-party dependencies that have no exploit path through
  this project; report those upstream, and tell us if we pin an affected
  version.

## What this project is not

`aiboxd` is a sandbox harness, not a hardened multi-tenant service. Running
`-backend=real` gives the daemon and its VMs capabilities over the host
(root, KVM, network namespaces). Treat the daemon's API as privileged: bind it
to a trusted interface, always set `-auth-token`/`AIBOXD_AUTH_TOKEN`, and do
not expose it to untrusted networks. Misconfiguration of that kind is a
deployment issue, not a vulnerability in this repository, but a report that the
defaults make safe deployment impossible is very much in scope.
