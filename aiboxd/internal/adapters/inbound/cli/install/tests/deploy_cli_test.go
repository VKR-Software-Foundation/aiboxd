package tests

import (
	"bytes"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/runtime/firecracker/config"
	"aiboxd/internal/tools/devgate/gates"
	"aiboxd/internal/tools/devgate/gates/proc"
)

// TestConformanceInvokesRunWithAConfig pins the harness's daemon invocation,
// which is the recipe the retired `make conformance` target used to hold. Three
// facts:
//
//  1. the daemon is started with the `run` subcommand — the primitive the service
//     uses — and not with the retired flat flags;
//  2. its settings reach it through a -config file, so the harness spawns nothing
//     to set them and nothing to relay its output;
//  3. no shell-level daemonising, and no shell relaying of the daemon's output.
//
// The argv is asserted through proc.SetCommand rather than as text: what matters
// is what the process is spawned with, which a comment or a variable name in a
// shell recipe could not settle either way.
//
// MUTATION: revert to proc.Command(bin, "-http", ...) with no subcommand or drop
// the -config argument. Either reddens here before the gate is even run.
func TestConformanceInvokesRunWithAConfig(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"aiboxd", "conformance"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "conformance", "one.test.mjs"), []byte("// test\n"), 0o644); err != nil {
		t.Fatalf("write test file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "conformance", "live.mjs"), []byte("// driver\n"), 0o644); err != nil {
		t.Fatalf("write driver: %v", err)
	}

	spawned := 0
	var daemonArgs []string
	// The readiness poll is answered by a real loopback listener on a
	// kernel-assigned port, so the test never depends on timing or sleeps; the
	// daemon stand-in only has to stay alive.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})}
	go srv.Serve(ln)
	defer srv.Close()
	defer gates.SetFreePort(func() (int, error) { return port, nil })()

	defer proc.SetCommand(func(name string, args ...string) *exec.Cmd {
		if filepath.Base(name) == "node" && len(args) == 1 && args[0] == "--version" {
			return exec.Command("/bin/sh", "-c", "echo v26.5.0")
		}
		if filepath.Base(name) == "aiboxd" {
			spawned++
			daemonArgs = args
			return exec.Command("/bin/sh", "-c", "exec sleep 30")
		}
		return exec.Command("/bin/sh", "-c", "exit 0")
	})()

	var stdout, stderr bytes.Buffer
	if code := gates.Conformance(gates.ConformanceOptions{
		Go: "go", Node: "node", Npm: "npm", Ldflags: "-X x=y",
		Root: root, DirAiboxd: "aiboxd", DirConformance: "conformance",
	}, &stdout, &stderr); code != 0 {
		t.Fatalf("Conformance() = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	if spawned == 0 {
		t.Fatal("the harness never spawned the daemon; the assertion below would pass vacuously")
	}

	// `run` must be the SUBCOMMAND: the last argument, not a substring of the
	// binary path or of a config value.
	if len(daemonArgs) == 0 || daemonArgs[len(daemonArgs)-1] != "run" {
		t.Errorf("the daemon is spawned with %q, want the `run` subcommand last; `run` is the only "+
			"daemon entry point", daemonArgs)
	}
	// -config must carry a file path, so the settings do not come from argv.
	cfg, ok := flagValue(daemonArgs, "-config")
	if !ok {
		t.Fatalf("the daemon is spawned with %q, want a -config file; its configuration is a "+
			"file, not flags", daemonArgs)
	}
	if !strings.HasSuffix(cfg, "config.toml") {
		t.Errorf("-config names %q, want the written config.toml the harness creates", cfg)
	}
	for _, a := range daemonArgs {
		for _, retired := range []string{"-http", "-dns", "-backend"} {
			if a == retired {
				t.Errorf("the daemon is spawned with the retired flat flag %q; its settings come "+
					"from the -config file", a)
			}
		}
	}
}

// flagValue returns the argument following flag, and whether flag was present.
func flagValue(args []string, flag string) (string, bool) {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1], true
		}
	}
	return "", false
}

// TestContribServiceUnitIsSimpleAndRunsThePrimitive pins the unit file, which no Go
// test would otherwise see. It is the deployment's whole interface to the daemon:
//
//  1. `Type=simple` — `run` is a foreground process, so systemd must treat it as
//     one and not wait for a readiness notification the daemon does not send;
//  2. `ExecStart=<abs>/aiboxd -config ... run` — the primitive, with settings in
//     a file, and an ABSOLUTE path (systemd inherits no PATH);
//  3. `Restart=on-failure` — a crash comes back, a `systemctl stop` (exit 0) stays
//     stopped;
//  4. no `nohup`/`setsid`/`&`/`StandardOutput=`-to-a-file — the header says why.
//
// MUTATION: add `nohup`/`setsid` (the process would escape systemd's supervision
// and the unit would stop being able to kill it), or drop `run` (the unit would
// start a binary with no command and exit 2).
func TestContribServiceUnitIsSimpleAndRunsThePrimitive(t *testing.T) {
	src := idReadFile(t, "../../../../../../contrib/aiboxd.service")

	for _, want := range []string{
		"Type=simple",
		"ExecStart=<BINARY> -config <CONFIG_PATH> run",
		"ExecReload=/bin/kill -HUP $MAINPID",
		"Restart=on-failure",
		"User=root",
		"AmbientCapabilities=",
		// The BOUNDING SET, pinned by exact spelling. systemd matches directive
		// names case-sensitively and ignores an unknown one with only a warning,
		// so a lower-case `capabilityBoundingSet=` (the capitalisation Go and
		// most config keys use) silently drops the hardening the header block
		// argues for — the unit starts, `systemctl status` is green, and the
		// restriction simply is not there. Observed on systemd 262:
		//   Unknown key 'capabilityBoundingSet' in options.Section [Service], ignoring.
		// MUTATION: lower-case the `C` again -> this reds, naming the directive
		// systemd refused.
		// CAP_SETFCAP in BOTH sets. The ingest pipeline removes the
		// security.capability xattr from every image file (a deliberate strip of a
		// grant the sandbox must not inherit), and removexattr on that attribute
		// needs CAP_SETFCAP. Omitting it makes every materialize fail with
		// "remove security.capability ...: operation not permitted" — which stays
		// INVISIBLE while a typo makes the bounding set a no-op, because an
		// unbounded root process has the capability anyway.
		//
		// Checked per-LINE, not as a bare substring: "CAP_SETFCAP" appears on the
		// CapabilityBoundingSet line, so a plain Contains would stay green with it
		// deleted from AmbientCapabilities. Measured: that mutation passed the
		// bare-substring form of this assertion, which is why it is written this
		// way.
		"CapabilityBoundingSet=CAP_NET_ADMIN",
		// The descriptor budget, without which systemd's default of 1024 sits
		// BELOW the per-VMM limit the jailer is handed and the first create fails.
		"LimitNOFILE=",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("contrib/aiboxd.service does not contain %q", want)
		}
	}
	// Both capability directives must CARRY CAP_SETFCAP, asserted per-line so one
	// line having it cannot satisfy the other. The helpers below are the same
	// directive lookup the rest of this file uses, so a commented-out line is not
	// mistaken for a setting.
	for _, directive := range []string{"AmbientCapabilities=", "CapabilityBoundingSet="} {
		line, ok := directiveLine(src, directive)
		if !ok {
			t.Errorf("contrib/aiboxd.service has no %s directive", directive)
			continue
		}
		if !strings.Contains(line, "CAP_SETFCAP") {
			t.Errorf("%s does not carry CAP_SETFCAP: %q; the ingest pipeline removes "+
				"security.capability from every image file and removexattr on that "+
				"attribute needs it, so every materialize fails with EPERM", directive, line)
		}
	}
	// The two capability sets are pinned EXACTLY and SEPARATELY. They are not
	// the same set: CAP_KILL and CAP_MKNOD are in the bounding set and not in
	// AmbientCapabilities. The daemon runs as root and SIGKILLs the VMM
	// (proc.Kill -> syscall.Kill(pid, SIGKILL)); the jailer drops the VMM to the
	// non-root RunUID (jail.CheckConfinement refuses uid 0), and kill(2) refuses
	// a cross-uid signal unless the sender holds CAP_KILL. Dropping CAP_KILL from
	// the bounding set makes every Stop and sweep fail with EPERM. CAP_MKNOD is
	// bounding-only because the daemon itself never calls mknod(2): the
	// Firecracker jailer child runs as root and creates its jail device nodes
	// from the bounded capability.
	//
	// MUTATION: remove CAP_KILL or CAP_MKNOD from CapabilityBoundingSet, or add
	// either to AmbientCapabilities -> this reds.
	for _, tc := range []struct{ directive, want string }{
		{"AmbientCapabilities=", "AmbientCapabilities=CAP_NET_ADMIN CAP_SYS_ADMIN CAP_CHOWN CAP_SETUID CAP_SETGID CAP_DAC_OVERRIDE CAP_SETFCAP CAP_SYS_PTRACE CAP_FOWNER"},
		{"CapabilityBoundingSet=", "CapabilityBoundingSet=CAP_NET_ADMIN CAP_SYS_ADMIN CAP_CHOWN CAP_MKNOD CAP_SETUID CAP_SETGID CAP_DAC_OVERRIDE CAP_SETFCAP CAP_KILL CAP_SYS_PTRACE CAP_FOWNER"},
	} {
		line, ok := directiveLine(src, tc.directive)
		if !ok {
			t.Errorf("contrib/aiboxd.service has no %s directive", tc.directive)
			continue
		}
		if line != tc.want {
			t.Errorf("%s = %q, want %q", tc.directive, line, tc.want)
		}
	}
	// The CAP_KILL entry must be EXPLAINED in the header, not left as a silent
	// difference between the two sets. The header must name the capability and
	// the non-root RunUID it is needed for.
	header := src
	if i := strings.Index(src, "[Unit]"); i >= 0 {
		header = src[:i]
	}
	for _, want := range []string{"CAP_KILL", "RunUID"} {
		if !strings.Contains(header, want) {
			t.Errorf("the header does not explain why CAP_KILL is in CapabilityBoundingSet "+
				"(missing %q): the daemon SIGKILLs a VMM dropped to the non-root RunUID, and "+
				"kill(2) needs CAP_KILL for a cross-uid signal", want)
		}
	}
	for _, forbidden := range []string{"nohup", "setsid", "PIDFile=", "StandardOutput=file", "StandardError=file"} {
		// Only DIRECTIVES are refused: the header must be free to SAY that
		// nohup/setsid are never needed, which is the whole point of the file.
		if strings.Contains(directives(src), forbidden) {
			t.Errorf("contrib/aiboxd.service contains %q in a directive; `run` is a "+
				"foreground process and systemd is its supervisor, so daemonising it here "+
				"would escape that", forbidden)
		}
	}
	// The header must say the two things an operator asks of a service file: that
	// no nohup/setsid is needed, and how activation works now that a live install
	// drives systemctl while a staged install does not.
	if !strings.Contains(src, "nohup") || !strings.Contains(src, "setsid") {
		t.Errorf("the header does not explain that nohup/setsid are never needed; the reader " +
			"who expects to add them is exactly who this file must answer")
	}
	unitHeader := src
	if i := strings.Index(src, "[Unit]"); i >= 0 {
		unitHeader = src[:i]
	}
	for _, want := range []string{"systemctl", "-destdir", "warns"} {
		if !strings.Contains(unitHeader, want) {
			t.Errorf("the header does not document live systemd activation (missing %q)", want)
		}
	}
	if strings.Contains(unitHeader, "NOT ENABLED") {
		t.Errorf("the header still says the unit is NOT ENABLED; a live install now enables and restarts it")
	}
}

// TestContribServiceUnitKeepsMknodBoundingOnly pins the narrow CAP_MKNOD grant:
// the daemon makes no mknod(2) call of its own, so CAP_MKNOD must not be
// ambient, while the Firecracker jailer child runs as root and needs the bounded
// capability to create its jail device nodes. The header must say so, and must
// note the jailer uses pivot_root rather than chroot(2) (no CAP_SYS_CHROOT).
func TestContribServiceUnitKeepsMknodBoundingOnly(t *testing.T) {
	src := idReadFile(t, "../../../../../../contrib/aiboxd.service")

	ambient, ok := directiveLine(src, "AmbientCapabilities=")
	if !ok {
		t.Fatal("contrib/aiboxd.service has no AmbientCapabilities= directive")
	}
	if strings.Contains(ambient, "CAP_MKNOD") {
		t.Errorf("AmbientCapabilities carries CAP_MKNOD: %q; the daemon has no mknod(2) call, "+
			"and the root jailer child inherits the bounded capability without an ambient grant", ambient)
	}
	bounding, ok := directiveLine(src, "CapabilityBoundingSet=")
	if !ok {
		t.Fatal("contrib/aiboxd.service has no CapabilityBoundingSet= directive")
	}
	if !strings.Contains(bounding, "CAP_MKNOD") {
		t.Errorf("CapabilityBoundingSet dropped CAP_MKNOD: %q; the Firecracker jailer child "+
			"creates jail device nodes as root and inherits the bounded capability", bounding)
	}

	header := src
	if i := strings.Index(src, "[Unit]"); i >= 0 {
		header = src[:i]
	}
	for _, want := range []string{"CAP_MKNOD", "jailer", "pivot_root"} {
		if !strings.Contains(header, want) {
			t.Errorf("the header does not explain the CAP_MKNOD bounding-only rationale "+
				"(missing %q): the daemon does not mknod, the jailer child does, and the jailer "+
				"uses pivot_root rather than chroot", want)
		}
	}
}

// TestContribServiceUnitHardeningDirectives pins the hardening directives and
// the two capabilities the code paths actually need:
//
//   - CAP_SYS_PTRACE: /proc/<pid>/{root,exe,ns/mnt,ns/net} probes of the
//     RunUID VMM pass through ptrace_may_access (jail/check.go,
//     sweep/ownership.go, reconcile.go). Without it every ownership probe
//     fails EACCES.
//   - CAP_FOWNER: containerd extraction lchown+lchmods image-owned files and
//     ingest/sanitise.go chmods them, which requires inode_owner_or_capable.
//
// CAP_NET_RAW, CAP_SYS_CHROOT, CAP_SYS_RESOURCE, CAP_FSETID and
// CAP_NET_BIND_SERVICE are deliberately NOT granted. The firewall default
// prefers nft/iptables-nft (CAP_NET_ADMIN); legacy iptables needs CAP_NET_RAW
// plus a writable /run/xtables.lock, which is documented rather than granted.
// The jailer uses pivot_root, not chroot, so CAP_SYS_CHROOT stays out.
//
// MUTATION: drop one of the directives, add a refused capability, or re-enable
// PrivateDevices/ProtectProc/ProcSubset/RestrictSUIDSGID -> this reds.
func TestContribServiceUnitHardeningDirectives(t *testing.T) {
	src := idReadFile(t, "../../../../../../contrib/aiboxd.service")

	exact := map[string]bool{}
	for _, line := range strings.Split(src, "\n") {
		exact[strings.TrimSpace(line)] = true
	}
	for _, want := range []string{
		"RuntimeDirectory=netns",
		"RuntimeDirectoryMode=0755",
		"PrivateTmp=yes",
		"ProtectSystem=strict",
		"ReadWritePaths=/var/log -/run/xtables.lock",
		"ProtectHome=true",
		"NoNewPrivileges=yes",
		"ProtectKernelModules=yes",
		"ProtectKernelLogs=yes",
		"ProtectKernelTunables=no",
		"ProtectControlGroups=no",
		"ProtectClock=yes",
		"ProtectHostname=yes",
		"RestrictNamespaces=net mnt",
		"RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK",
		"DevicePolicy=closed",
		"LockPersonality=yes",
		"RestrictRealtime=yes",
		"SystemCallArchitectures=native",
		"Delegate=yes",
		"DelegateSubgroup=" + config.DelegateSubgroup,
	} {
		if !exact[want] {
			t.Errorf("contrib/aiboxd.service does not contain directive %q", want)
		}
	}
	if !strings.Contains(directives(src), "DelegateSubgroup="+config.DelegateSubgroup) {
		t.Errorf("contrib/aiboxd.service does not set DelegateSubgroup=%s; the daemon must run "+
			"in a process-free parent cgroup so the jailer can enable controllers in "+
			"aiboxd.service/cgroup.subtree_control", config.DelegateSubgroup)
	}

	allows := directiveLines(src, "DeviceAllow=")
	wantAllows := map[string]bool{
		"DeviceAllow=/dev/char/10:232 rwm": false,
		"DeviceAllow=/dev/char/10:200 rwm": false,
		"DeviceAllow=/dev/char/10:257 rwm": false,
	}
	for _, line := range allows {
		if _, ok := wantAllows[line]; ok {
			wantAllows[line] = true
		}
	}
	for line, seen := range wantAllows {
		if !seen {
			t.Errorf("contrib/aiboxd.service is missing %q (have %v)", line, allows)
		}
	}

	d := directives(src)
	for _, forbidden := range []string{
		"RestrictSUIDSGID", "ProtectProc", "ProcSubset", "PrivateDevices",
		"RuntimeDirectoryPreserve", "Preserve",
	} {
		if strings.Contains(d, forbidden) {
			t.Errorf("contrib/aiboxd.service sets %q; the hardening pass deliberately omits it", forbidden)
		}
	}
	if strings.Contains(d, "ProtectControlGroups=yes") {
		t.Errorf("contrib/aiboxd.service sets ProtectControlGroups=yes: that mounts /sys/fs/cgroup " +
			"read-only, so the jailer cannot create per-VM cgroups under the Delegate=yes subtree")
	}

	for _, directive := range []string{"AmbientCapabilities=", "CapabilityBoundingSet="} {
		line, ok := directiveLine(src, directive)
		if !ok {
			t.Fatalf("contrib/aiboxd.service has no %s directive", directive)
		}
		for _, capName := range []string{
			"CAP_NET_RAW", "CAP_SYS_CHROOT", "CAP_SYS_RESOURCE",
			"CAP_FSETID", "CAP_NET_BIND_SERVICE",
		} {
			if strings.Contains(line, capName) {
				t.Errorf("%s carries %s: %q; that capability is deliberately not granted", directive, capName, line)
			}
		}
	}

	header := src
	if i := strings.Index(src, "[Unit]"); i >= 0 {
		header = src[:i]
	}
	for _, want := range []string{
		"CAP_SYS_PTRACE", "ptrace_may_access", "jail/check.go",
		"sweep/ownership.go", "reconcile.go",
		"CAP_FOWNER", "lchown", "ingest/sanitise.go",
		"CAP_NET_RAW", "xtables.lock",
		"CAP_SYS_RESOURCE", "CAP_SYS_CHROOT",
	} {
		if !strings.Contains(header, want) {
			t.Errorf("the header does not explain %q", want)
		}
	}
}

// TestContribServiceUnitDocumentationIsUnset: the unit must carry no
// Documentation= directive until a published URL exists.
//
// The template is embedded in the binary and written into every operator's
// installed unit, so whatever it names ships. The public repository does not
// exist yet, and naming one that does not resolve would be worse than silence;
// so the correct current state is NO directive, and this pins it.
//
// The check names no host on purpose. An earlier version listed the project's
// own domains and refused them, which put those domains in the test suite — the
// same disclosure, one file sideways. A shape check ("is it a public host?")
// was also tried and rejected: a privately-served domain is indistinguishable
// from a public one by name alone. Only an exact rule survives review, so the
// rule is exact: unset until the URL is chosen.
//
// When the URL is chosen, replace this with a test that pins that exact value.
func TestContribServiceUnitDocumentationIsUnset(t *testing.T) {
	src := idReadFile(t, "../../../../../../contrib/aiboxd.service")
	if line, ok := directiveLine(src, "Documentation="); ok {
		t.Errorf("contrib/aiboxd.service sets %s; the public URL is not chosen yet, and the unit is embedded in the binary so it ships to every operator", line)
	}
	if !strings.Contains(src, "embedded") {
		t.Errorf("the header does not say the template is embedded in the binary")
	}
	if !strings.Contains(src, "aiboxd install") {
		t.Errorf("the header does not name the installer that substitutes the placeholders")
	}
}

// directives is src without comment and blank lines, so a test can refuse a token
// in the unit's DIRECTIVES while the header stays free to explain it.
func directives(src string) string {
	var b strings.Builder
	for _, line := range strings.Split(src, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			continue
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String()
}

// directiveLine returns the single directive line in src that begins with prefix,
// and whether there was one. It skips comment and blank lines with the same rule
// as directives, so a header comment mentioning a key is never mistaken for the
// key being SET, and it lower-cases nothing: systemd's names are case-sensitive
// and this helper's job is to report exactly what the file would.
func directiveLine(src, prefix string) (string, bool) {
	for _, line := range strings.Split(src, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			continue
		}
		if strings.HasPrefix(trimmed, prefix) {
			return trimmed, true
		}
	}
	return "", false
}

// directiveLines returns every directive line in src that begins with prefix.
func directiveLines(src, prefix string) []string {
	var out []string
	for _, line := range strings.Split(src, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			continue
		}
		if strings.HasPrefix(trimmed, prefix) {
			out = append(out, trimmed)
		}
	}
	return out
}

// idReadFile reads p, failing the test on error. It is the one line every test in
// this file that reads a tracked file needs, and it keeps the failure message
// naming the path rather than an errno.
func idReadFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	return string(b)
}
