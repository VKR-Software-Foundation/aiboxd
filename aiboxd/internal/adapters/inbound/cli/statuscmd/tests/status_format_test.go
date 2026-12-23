package tests

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// TestStatusPrintsServerSectionWithAlignedKeyValueRows pins the docker-info
// convention: a Server: header, then one-space-indented `Key: value` rows whose
// values start in one aligned column.
func TestStatusPrintsServerSectionWithAlignedKeyValueRows(t *testing.T) {
	_, out, _ := cli(t, nil, "status", "-backend=fake", "-chroot-base", t.TempDir())
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) < 2 || lines[0] != "Server:" {
		t.Fatalf("status output does not start with the Server: section header:\n%s", out)
	}
	for _, line := range lines[1:] {
		if !strings.HasPrefix(line, " ") {
			t.Errorf("row %q is not indented under Server:", line)
		}
		if !strings.Contains(line, ": ") {
			t.Errorf("row %q is not a Key: value pair", line)
		}
	}
	backendLine, ok := findRow(out, "backend")
	if !ok {
		t.Fatalf("status has no backend row:\n%s", out)
	}
	listenerLine, ok := findRow(out, "listener")
	if !ok {
		t.Fatalf("status has no listener row:\n%s", out)
	}
	if valueColumn(backendLine) != valueColumn(listenerLine) {
		t.Errorf("values are not aligned:\n%q\n%q", backendLine, listenerLine)
	}
	for _, longForm := range []string{
		"the CLI demo, no socket",
		"nothing is sized against the host",
		"no headroom computed",
	} {
		if strings.Contains(out, longForm) {
			t.Errorf("default status output carries long-form prose %q:\n%s", longForm, out)
		}
	}
}

func valueColumn(line string) int {
	colon := strings.Index(line, ":")
	if colon < 0 {
		return -1
	}
	i := colon + 1
	for i < len(line) && line[i] == ' ' {
		i++
	}
	return i
}

// TestStatusReportsLiveSandboxCountWhenDaemonIsUp: with an open listener and a
// readable token the report dials the daemon and prints the real count.
func TestStatusReportsLiveSandboxCountWhenDaemonIsUp(t *testing.T) {
	const token = "the-daemons-token"
	var mu sync.Mutex
	var authHeaders []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		authHeaders = append(authHeaders, r.Header.Get("Authorization"))
		mu.Unlock()
		if r.Method == http.MethodGet && r.URL.Path == "/v2/sandboxes" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"sandboxes":[{"name":"sb-1","status":"running"},` +
				`{"name":"sb-2","status":"stopped"}],"pagination":{"count":2,"next":null}}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte(token+"\n"), 0o600); err != nil {
		t.Fatalf("write token: %v", err)
	}
	addr := strings.TrimPrefix(srv.URL, "http://")
	_, out, _ := cli(t, nil, "status", "-backend=fake", "-http="+addr,
		"-token-file="+tokenPath, "-chroot-base", t.TempDir())
	row, ok := findRow(out, "sandboxes")
	if !ok {
		t.Fatalf("status has no sandboxes row:\n%s", out)
	}
	if !strings.Contains(row, "2") || strings.Contains(row, "unavailable") {
		t.Errorf("sandboxes row = %q, want the live count 2", row)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(authHeaders) == 0 || authHeaders[0] != "Bearer "+token {
		t.Errorf("daemon received Authorization headers %v, want Bearer %s", authHeaders, token)
	}
}

// TestStatusSandboxesUnavailableWhenDaemonIsDown: a closed listener is reported
// as daemon not running, and no HTTP request is attempted.
func TestStatusSandboxesUnavailableWhenDaemonIsDown(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := l.Addr().String()
	l.Close()
	_, out, _ := cli(t, nil, "status", "-backend=fake", "-http="+addr,
		"-chroot-base", t.TempDir())
	row, ok := findRow(out, "sandboxes")
	if !ok {
		t.Fatalf("status has no sandboxes row:\n%s", out)
	}
	if !strings.Contains(row, "unavailable (daemon not running)") {
		t.Errorf("sandboxes row = %q, want unavailable (daemon not running)", row)
	}
}

// TestStatusSandboxesUnavailableWhenTokenIsNotReadable: an open listener with no
// readable credential is a DISTINCT reason from a dead daemon, and must not dial.
func TestStatusSandboxesUnavailableWhenTokenIsNotReadable(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		http.NotFound(w, r)
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	_, out, _ := cli(t, nil, "status", "-backend=fake", "-http="+addr,
		"-chroot-base", t.TempDir())
	row, ok := findRow(out, "sandboxes")
	if !ok {
		t.Fatalf("status has no sandboxes row:\n%s", out)
	}
	if !strings.Contains(row, "unavailable (token not readable)") {
		t.Errorf("sandboxes row = %q, want unavailable (token not readable)", row)
	}
	if requests != 0 {
		t.Errorf("status dialled the daemon %d time(s) without a token", requests)
	}
}

// TestStatusSandboxesUnavailableOnClientError: an open listener with a token and
// a failing daemon gets the short client reason, distinct from the other two.
func TestStatusSandboxesUnavailableOnClientError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"code":"boom","message":"kaput"}}`))
	}))
	defer srv.Close()
	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte("token\n"), 0o600); err != nil {
		t.Fatalf("write token: %v", err)
	}
	addr := strings.TrimPrefix(srv.URL, "http://")
	_, out, _ := cli(t, nil, "status", "-backend=fake", "-http="+addr,
		"-token-file="+tokenPath, "-chroot-base", t.TempDir())
	row, ok := findRow(out, "sandboxes")
	if !ok {
		t.Fatalf("status has no sandboxes row:\n%s", out)
	}
	if !strings.Contains(row, "unavailable (boom)") {
		t.Errorf("sandboxes row = %q, want unavailable (boom)", row)
	}
}
