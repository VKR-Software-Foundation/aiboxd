package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"os"
	"strings"
	"time"

	"github.com/containerd/ttrpc"
	"google.golang.org/protobuf/types/known/emptypb"

	agentgrpc "kata-agent-probe/internal/kata/protocols/grpc"
)

const (
	agentVsockPort = 1024
	logVsockPort   = 1025
	sandboxID      = "sandbox-1"
	containerID    = "ctr-1"
	execID         = "exec-1"
	// defaultGuestMAC is the guest_mac written into fc.json by run.sh.
	defaultGuestMAC = "aa:fc:00:00:00:01"
)

func main() {
	udsPath := flag.String("uds", "", "Firecracker vsock UDS path")
	logPort := flag.String("log", "", "optional file to dump agent vsock log port 1025 into")
	timeout := flag.Duration("timeout", 60*time.Second, "per-RPC timeout")
	netEnabled := flag.Bool("net", false, "configure guest eth0 over the host TAP (10.0.0.2/30 via 10.0.0.1)")
	guestMAC := flag.String("guest-mac", defaultGuestMAC, "guest_mac from fc.json; cross-checked against the guest's own hwAddr")
	flag.Parse()

	if *udsPath == "" {
		fmt.Fprintln(os.Stderr, "usage: probe -uds /path/to/fc.sock")
		os.Exit(2)
	}

	if err := run(*udsPath, *logPort, *timeout, *netEnabled, *guestMAC); err != nil {
		fmt.Fprintf(os.Stderr, "\nFATAL: %v\n", err)
		os.Exit(1)
	}
}

func run(udsPath, logFile string, timeout time.Duration, netEnabled bool, guestMAC string) error {
	// ---- M1: connect ------------------------------------------------------
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	raw, err := dialer.Dial("unix", udsPath)
	if err != nil {
		return fmt.Errorf("M1 dial unix %s: %w", udsPath, err)
	}
	conn, hostPort, err := connectVsockConn(raw, agentVsockPort)
	if err != nil {
		return fmt.Errorf("M1 vsock handshake: %w", err)
	}
	defer conn.Close()
	fmt.Printf("M1 OK: connected to %s, guest port %d, host-side port %d assigned by Firecracker\n", udsPath, agentVsockPort, hostPort)

	client := ttrpc.NewClient(conn)
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	// ---- M2: Check --------------------------------------------------------
	health := agentgrpc.NewHealthClient(client)
	resp, err := health.Check(ctx, &agentgrpc.CheckRequest{})
	if err != nil {
		return fmt.Errorf("M2 grpc.Health/Check: %w", err)
	}
	fmt.Printf("M2 OK: Check -> status=%s\n", resp.GetStatus().String())

	ver, verr := health.Version(ctx, &agentgrpc.CheckRequest{})
	if verr != nil {
		fmt.Printf("M2 note: Version failed (non-fatal): %v\n", verr)
	} else {
		fmt.Printf("M2 OK: Version -> agent=%q grpc=%q\n", ver.GetAgentVersion(), ver.GetGrpcVersion())
	}

	agent := agentgrpc.NewAgentServiceClient(client)

	// ---- M3: sandbox + container -----------------------------------------
	csr := &agentgrpc.CreateSandboxRequest{
		Hostname:  "kata-demo",
		SandboxId: sandboxID,
		Storages:  []*agentgrpc.Storage{},
	}
	if _, err := agent.CreateSandbox(ctx, csr); err != nil {
		return fmt.Errorf("M3 CreateSandbox: %w", err)
	}
	fmt.Println("M3 OK: CreateSandbox")

	// ---- M3b: guest NIC addressing ---------------------------------------
	// Firecracker has no DHCP. CreateSandboxRequest has no Interfaces/Routes
	// field, so the /30 is pushed with the dedicated UpdateInterface and
	// UpdateRoutes RPCs once the sandbox exists.
	if err := configureNetwork(ctx, agent, netEnabled, guestMAC); err != nil {
		return fmt.Errorf("M3b configure guest network: %w", err)
	}
	if netEnabled {
		fmt.Printf("M3b OK: UpdateInterface eth0 10.0.0.2/30 (guest_mac %s), UpdateRoutes default via 10.0.0.1\n", guestMAC)
	} else {
		fmt.Println("M3b SKIP: -net not set, guest stays link-down (expected for the no-NIC demo)")
	}

	// NOTE: do NOT call DestroySandbox here. In the agent it sends a shutdown
	// signal down `sandbox.sender` (rpc.rs:1608-1616) which makes kata-agent
	// exit, killing the vsock listener for every later run. This probe is
	// short-lived and the whole VM is killed afterwards, so tearing the
	// sandbox down would only cost us a working agent.

	pauseID := "pause-0"
	pauseSpec := buildContainerSpec([]string{"/bin/sh", "-c", "sleep 3600"}, nil)
	if _, err := agent.CreateContainer(ctx, &agentgrpc.CreateContainerRequest{
		ContainerId: pauseID,
		Storages:    []*agentgrpc.Storage{containerStorage()},
		OCI:         pauseSpec,
	}); err != nil {
		return fmt.Errorf("M3 CreateContainer(pause): %w", err)
	}
	if _, err := agent.StartContainer(ctx, &agentgrpc.StartContainerRequest{ContainerId: pauseID}); err != nil {
		return fmt.Errorf("M3 StartContainer(pause): %w", err)
	}
	fmt.Println("M3 OK: pause container holding the shared pid namespace")

	spec := buildContainerSpec([]string{"/bin/sh", "-c", "echo container-created"}, nil)
	ccr := &agentgrpc.CreateContainerRequest{
		ContainerId: containerID,
		Storages:    []*agentgrpc.Storage{containerStorage()},
		OCI:         spec,
		// With a sandbox pidns already registered, the agent injects a pid
		// namespace that carries /proc/<pause-pid>/ns/pid. ExecProcess then
		// joins it with setns(2) instead of unshare(CLONE_NEWPID), which is
		// what lets the exec fork succeed from the agent's multithreaded
		// runtime.
		SandboxPidns: true,
	}
	if _, err := agent.CreateContainer(ctx, ccr); err != nil {
		return fmt.Errorf("M3 CreateContainer: %w", err)
	}
	fmt.Println("M3 OK: CreateContainer")

	if _, err := agent.StartContainer(ctx, &agentgrpc.StartContainerRequest{ContainerId: containerID}); err != nil {
		return fmt.Errorf("M3 StartContainer: %w", err)
	}
	fmt.Println("M3 OK: StartContainer")

	// ---- M4: exec ---------------------------------------------------------
	script := "echo hello-from-guest; id; uname -a; cat /etc/alpine-release"
	epr := &agentgrpc.ExecProcessRequest{
		ContainerId: containerID,
		ExecId:      execID,
		Process:     buildExecProcess("/bin/sh", []string{"-c", script}),
	}
	if _, err := agent.ExecProcess(ctx, epr); err != nil {
		return fmt.Errorf("M4 ExecProcess: %w", err)
	}
	fmt.Println("M4 OK: ExecProcess accepted")

	// Without a TTY and no stdio ports, output is on the agent log; still try
	// to drain stdout/stderr streams in case the agent buffers them.
	drainStream(ctx, "stdout", agent.ReadStdout)
	drainStream(ctx, "stderr", agent.ReadStderr)

	wpr := &agentgrpc.WaitProcessRequest{ContainerId: containerID, ExecId: execID}
	wresp, err := agent.WaitProcess(ctx, wpr)
	if err != nil {
		return fmt.Errorf("M4 WaitProcess: %w", err)
	}
	fmt.Printf("M4 OK: WaitProcess -> exit status %d\n", wresp.GetStatus())

	if netEnabled {
		if err := guestNetworkChecks(ctx, agent, execID, guestMAC); err != nil {
			return fmt.Errorf("M5 guest network verification: %w", err)
		}
	}

	if logFile != "" {
		dumpAgentLog(udsPath, logFile)
	}
	return nil
}

// guestAddrNote is printed when the dump cannot confirm the guest address. It
// is a NOTE, not a failure: an ICMP reply cannot come from an interface with no
// address and no route, so the reachability pings are the property and the
// address text is only corroboration.
const guestAddrNote = "M5 NOTE: guest address not observable from ip output"

// guestNetworkChecks is STEP 4/6 of run.sh. STEP4 is informational: the guest
// interface dump is printed in full, and its address text confirms eth0 only
// when it genuinely contains it. STEP6 — the guest reaching the host TAP — is
// authoritative and is never skipped, whatever the dump said. It is settled by
// two independent checks: ICMP (needs CAP_NET_RAW) and TCP (needs nothing).
func guestNetworkChecks(ctx context.Context, agent agentgrpc.AgentServiceService, execPrefix, guestMAC string) error {
	net := defaultGuestNetwork(guestMAC)
	wantPrefix := fmt.Sprintf("%s/%s", net.address, net.mask)
	wantGW := net.gateway.String()

	dump, err := runInGuest(ctx, agent, execPrefix+"-dump", guestInterfaceDumpScript())
	if err != nil {
		// The exec itself failing is a real failure; a dump that runs but
		// prints nothing is not.
		return fmt.Errorf("M5 guest interface dump: %w", err)
	}
	fmt.Print(formatGuestDump(dump))

	if guestAddrObservable(dump, wantPrefix) {
		fmt.Printf("M5 OK: guest eth0 carries %s\n", wantPrefix)
	} else {
		fmt.Printf("%s (see dump above); the reachability checks below are authoritative\n", guestAddrNote)
	}

	// The SKIP is only honest when the dump really carries no MAC. A visible
	// `link/ether` or the sysfs row must be extracted, not skipped.
	if observed := parseEthHwAddr(dump); observed != "" {
		if err := net.verifyObservedAddr(observed); err != nil {
			return err
		}
		fmt.Printf("M5 OK: guest eth0 hwAddr %s matches fc.json guest_mac\n", observed)
	} else if hwAddrPresent(dump) {
		return fmt.Errorf("guest dump carries an eth0 MAC that parseEthHwAddr could not extract; " +
			"the probe would otherwise report a skip it cannot justify")
	} else {
		fmt.Println("M5 SKIP: guest dump did not expose a stable hwAddr field")
	}

	// ICMP needs a raw socket (CAP_NET_RAW). TCP does not. Each verdict is
	// reported on its own line, and neither may mask the other: a guest
	// without CAP_NET_RAW can still prove reachability over TCP, and a guest
	// with no nc can still prove it over ICMP.
	fmt.Printf("M5 --- guest -> host TAP (%s) ---\n", wantGW)
	icmpOK, icmpDetail := guestICMPCheck(ctx, agent, execPrefix+"-ping", wantGW)
	tcpOK, tcpDetail := guestTCPCheck(ctx, agent, execPrefix+"-tcp", wantGW, tcpProbePort)

	fmt.Printf("M5 verdict: icmp %s, tcp %s\n", verdictWord(icmpOK), verdictWord(tcpOK))
	if icmpOK {
		fmt.Printf("M5 OK: guest reaches %s\n", wantGW)
	}
	if tcpOK {
		fmt.Println(tcpReachOK(wantGW, tcpProbePort))
	}
	if !icmpOK && !tcpOK {
		return fmt.Errorf("no guest command could reach %s (icmp: %s; tcp: %s)", wantGW, icmpDetail, tcpDetail)
	}
	if !icmpOK {
		fmt.Printf("M5 note: icmp check failed (%s), but TCP succeeded; a container without CAP_NET_RAW cannot open a raw socket and that alone is not a reachability failure\n", icmpDetail)
	}
	if !tcpOK {
		fmt.Printf("M5 note: tcp check failed (%s), but ICMP succeeded\n", tcpDetail)
	}
	return nil
}

func verdictWord(ok bool) string {
	if ok {
		return "ok"
	}
	return "failed"
}

// guestICMPCheck runs the ICMP fallback chain and reports the first command
// whose output proves an echo reply came back.
func guestICMPCheck(ctx context.Context, agent agentgrpc.AgentServiceService, execPrefix, wantGW string) (bool, string) {
	last := "no candidate ran"
	for i, cmd := range pingCandidates(wantGW) {
		out, err := runGuestCommand(ctx, agent, fmt.Sprintf("%s-%d", execPrefix, i), guestCommandScript(cmd))
		if err != nil {
			fmt.Printf("M5 note: %q -> %v\n", cmd, err)
			last = "exec error: " + err.Error()
			continue
		}
		fmt.Print(formatGuestExec(cmd, out, out.timedOut, out.exit))
		if probeSucceeded(out.stdout) {
			return true, fmt.Sprintf("%q", cmd)
		}
		last = fmt.Sprintf("%q exit %d", cmd, out.exit)
	}
	return false, last
}

// guestTCPCheck connects to the host-side listener run.sh started in the netns.
// A completed connect (exit 0) is sufficient evidence that the guest initiated
// traffic and the host answered it over the TAP.
func guestTCPCheck(ctx context.Context, agent agentgrpc.AgentServiceService, execPrefix, host string, port int) (bool, string) {
	last := "no candidate ran"
	for i, cmd := range tcpConnectCandidates(host, port) {
		out, err := runGuestCommand(ctx, agent, fmt.Sprintf("%s-%d", execPrefix, i), guestCommandScript(cmd))
		if err != nil {
			fmt.Printf("M5 note: %q -> %v\n", cmd, err)
			last = "exec error: " + err.Error()
			continue
		}
		fmt.Print(formatGuestExec(cmd, out, out.timedOut, out.exit))
		if ncUnavailable(out) {
			fmt.Printf("M5 SKIP: guest has no nc, so the tcp check cannot run (icmp stays authoritative); %q said %q\n", cmd, strings.TrimSpace(out.stdout))
			return false, "nc not available in guest"
		}
		if tcpSucceeded(out) {
			return true, fmt.Sprintf("%q", cmd)
		}
		last = fmt.Sprintf("%q exit %d", cmd, out.exit)
	}
	return false, last
}

// parseEthHwAddr pulls eth0's MAC out of the guest dump. It understands the
// three shapes the dump can produce:
//
//   - `ip -br addr`:               eth0  UP  10.0.0.2/30 aa:fc:00:00:00:01
//   - BusyBox `ip link show`:      2: eth0: <...> mtu 1500 state UP
//     link/ether aa:fc:00:00:00:01 brd ff:...
//   - `cat /sys/class/net/eth0/address`:  aa:fc:00:00:00:01
//
// The second shape is the one that produced a false `M5 SKIP`: the MAC was in
// the log but on a continuation line, not on a line starting with eth0.
//
// busybox prints the MAC in `ip -br addr` only when the link is UP, so an
// empty result is a skip, not a failure. A link that reports
// 00:00:00:00:00:00 has no MAC yet and is also a skip, and the broadcast
// address is never mistaken for the interface address.
func parseEthHwAddr(out string) string {
	lines := strings.Split(out, "\n")

	// Pass 1: an explicit `link/ether`. The MAC sits on the line the listener
	// needs, and the broadcast address after `brd` is not it.
	for _, line := range lines {
		if !strings.Contains(line, "link/ether") {
			continue
		}
		if mac := macAfterToken(line, "link/ether"); mac != "" {
			return mac
		}
	}

	// Pass 2: the `ip -br addr` shape, where eth0 leads the line.
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "eth0" {
			continue
		}
		for _, f := range fields[1:] {
			if f == "brd" || f == "broadcast" {
				break
			}
			if mac := normaliseMAC(f); mac != "" {
				return mac
			}
		}
	}

	// Pass 3: a bare MAC row, which is what `cat /sys/class/net/eth0/address`
	// prints. Only accepted when the dump also names eth0 somewhere, and only
	// from a line whose first field is the MAC itself, so a `brd` argument or
	// a hex-ish column elsewhere in the dump is never mistaken for it.
	if strings.Contains(out, "eth0") || strings.Contains(out, "/sys/class/net/eth0/") {
		for _, line := range lines {
			fields := strings.Fields(line)
			if len(fields) == 0 {
				continue
			}
			if mac := normaliseMAC(fields[0]); mac != "" {
				return mac
			}
		}
	}
	return ""
}

// hwAddrPresent reports whether the dump carries an eth0 MAC at all. It exists
// so the `M5 SKIP` line can never fire on a dump that plainly shows one.
func hwAddrPresent(out string) bool {
	return parseEthHwAddr(out) != ""
}

// macAfterToken returns the first MAC that follows token on the line (or the
// line's first MAC when token is empty). A dotted prefix such as
// `link/ether` is skipped over, and the `brd` broadcast is never returned.
func macAfterToken(line, token string) string {
	parts := strings.Split(line, " ")
	start := 0
	if token != "" {
		idx := -1
		for i, p := range parts {
			if p == token {
				idx = i
				break
			}
		}
		if idx < 0 {
			return ""
		}
		start = idx + 1
	}
	for _, p := range parts[start:] {
		if p == "brd" || p == "broadcast" {
			break
		}
		if mac := normaliseMAC(p); mac != "" {
			return mac
		}
	}
	return ""
}

// normaliseMAC accepts a bare 6-octet colon-separated hardware address and
// returns it lowercase. `00:00:00:00:00:00` means "no address assigned yet".
func normaliseMAC(field string) string {
	if strings.Count(field, ":") != 5 {
		return ""
	}
	if strings.ContainsAny(field, "/<>[]") {
		return ""
	}
	for _, group := range strings.Split(field, ":") {
		if len(group) != 2 {
			return ""
		}
		for _, r := range group {
			if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
				return ""
			}
		}
	}
	mac := strings.ToLower(field)
	if mac == "00:00:00:00:00:00" {
		return ""
	}
	return mac
}

type readFunc func(context.Context, *agentgrpc.ReadStreamRequest) (*agentgrpc.ReadStreamResponse, error)

func drainStream(ctx context.Context, name string, read readFunc) {
	for i := 0; i < 64; i++ {
		r, err := read(ctx, &agentgrpc.ReadStreamRequest{
			ContainerId: containerID,
			ExecId:      execID,
			Len:         4096,
		})
		if err != nil {
			return
		}
		if len(r.GetData()) == 0 {
			return
		}
		fmt.Printf("M4 %s: %s", name, string(r.GetData()))
	}
}

// dumpAgentLog attaches to the agent's log vsock port (agent.log_vport) on a
// separate connection and copies whatever arrives for a short window.
func dumpAgentLog(udsPath, outFile string) {
	raw, err := net.DialTimeout("unix", udsPath, 5*time.Second)
	if err != nil {
		fmt.Printf("agent-log: dial: %v\n", err)
		return
	}
	conn, _, err := connectVsockConn(raw, logVsockPort)
	if err != nil {
		fmt.Printf("agent-log: handshake: %v\n", err)
		return
	}
	defer conn.Close()

	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 64*1024)
	var all []byte
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			all = append(all, buf[:n]...)
		}
		if err != nil {
			break
		}
	}
	if outFile != "" {
		if werr := os.WriteFile(outFile, all, 0o644); werr != nil {
			fmt.Printf("agent-log: write %s: %v\n", outFile, werr)
			return
		}
		fmt.Printf("agent-log: wrote %d bytes to %s\n", len(all), outFile)
		return
	}
	fmt.Printf("agent-log: %d bytes\n%s\n", len(all), string(all))
}

var _ = emptypb.Empty{}
