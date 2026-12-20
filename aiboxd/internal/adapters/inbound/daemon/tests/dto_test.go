package tests

import (
	"aiboxd/internal/adapters/inbound/daemon"

	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// --- status mapping --------------------------------------------------------

// --- DTO shape -------------------------------------------------------------

// requiredKeys lists the keys zod demands, with the validators.js line each
// came from. FINDINGS.md §3 records the same demands as observed errors.
var requiredKeys = map[string][]string{
	// validators.js:78-112 — Session, non-optional fields only.
	"session": {"id", "memory", "vcpus", "region", "timeout", "status",
		"requestedAt", "createdAt", "cwd", "updatedAt"},
	// validators.js:199-248 — Sandbox, non-optional fields only.
	"sandbox": {"name", "persistent", "createdAt", "updatedAt",
		"currentSessionId", "status"},
	// validators.js:140-149 — Command. exitCode is number|null.
	"command": {"id", "name", "args", "cwd", "sessionId", "exitCode", "startedAt"},
	// validators.js:113-117 — SandboxRoute.
	"route": {"url", "subdomain", "port"},
	// validators.js:136-139 — daemon.CursorPagination.
	"pagination": {"count", "next"},
}

// TestSessionCarriesEveryZodField asserts each DTO emits every key the SDK
// requires. A missing key is rejected by the SDK, so this is a hard gate.
func TestSessionCarriesEveryZodField(t *testing.T) {
	if len(requiredKeys["session"]) != 10 {
		t.Fatalf("requiredKeys[session] has %d entries; validators.js:78-112 declares 10", len(requiredKeys["session"]))
	}
	objects := map[string]any{
		"session":    goldenSession(),
		"sandbox":    goldenSandbox(),
		"command":    goldenCommand(),
		"route":      daemon.RouteDTO{URL: "https://x", Subdomain: "x", DHCPort: 3000},
		"pagination": daemon.CursorPagination{Count: 0, Next: nil},
	}
	for name, obj := range objects {
		keys := emittedKeys(t, obj)
		for _, want := range requiredKeys[name] {
			if !keys[want] {
				t.Errorf("%s is missing required key %q (keys emitted: %v)", name, want, sortedKeys(keys))
			}
		}
	}
}

// TestCommandKeyIsNameNotCommand: the command object's key is "name". Emitting
// "command" instead produces path=[command,name] expected string and the SDK
// refuses to parse the stream.
func TestCommandKeyIsNameNotCommand(t *testing.T) {
	raw, err := json.Marshal(daemon.CommandDTO{
		ID: "cmd_1", Name: "echo", Args: []string{"hi"},
		Cwd: "/vercel/sandbox", SessionID: "sess_1", ExitCode: ptr(0), StartedAt: 1700000000000,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !bytes.Contains(raw, []byte(`"name":"echo"`)) {
		t.Errorf("command JSON %s does not carry name", raw)
	}
	var asMap map[string]json.RawMessage
	if err := json.Unmarshal(raw, &asMap); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, ok := asMap["command"]; ok {
		t.Errorf("command JSON %s has a \"command\" key; the SDK reads \"name\" (validators.js:142)", raw)
	}
}

// TestPaginationNextIsExplicitNull: Next is *string, so a nil marshals as
// "next":null. The SDK's validator requires the key to be present (a missing
// key fails "expected string"), which is a different failure from a null one.
// This asserts on the raw bytes, because "next":null and an omitted key are
// indistinguishable through a map.
func TestPaginationNextIsExplicitNull(t *testing.T) {
	raw, err := json.Marshal(daemon.SandboxListResponse{
		Sandboxes:  []daemon.SandboxDTO{},
		Pagination: daemon.CursorPagination{Count: 0, Next: nil},
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !bytes.Contains(raw, []byte(`"next":null`)) {
		t.Errorf("list response %s lacks \"next\":null; an omitted key is rejected by the SDK (validators.js:136-139)", raw)
	}
	var probe struct {
		Pagination map[string]json.RawMessage `json:"pagination"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, ok := probe.Pagination["next"]; !ok {
		t.Errorf("list response %s omits the next key entirely", raw)
	}

	// The other half: a real cursor must still serialise as a string.
	raw, err = json.Marshal(daemon.CursorPagination{Count: 1, Next: ptr("cursor_2")})
	if err != nil {
		t.Fatalf("marshal cursor: %v", err)
	}
	if !bytes.Contains(raw, []byte(`"next":"cursor_2"`)) {
		t.Errorf("pagination with a cursor = %s, want next:\"cursor_2\"", raw)
	}
}

// TestGoldenResponses compares each DTO against a fixture byte for byte. No
// timestamp appears in a fixture: the constructors below use fixed values, so
// the comparison cannot depend on the wall clock.
func TestGoldenResponses(t *testing.T) {
	cases := []struct {
		name string
		file string
		got  any
	}{
		// capture.jsonl:2 is the real 382-byte create body; this DTO must
		// reproduce it exactly.
		{"create", "create_sandbox.json", daemon.CreateSandboxResponse{
			Sandbox: goldenSandbox(),
			Session: goldenSession(),
			Routes:  []daemon.RouteDTO{},
		}},
		{"get", "get_sandbox.json", daemon.SandboxAndSessionResponse{
			Sandbox: goldenSandbox(),
			Session: goldenSession(),
			Routes:  []daemon.RouteDTO{},
		}},
		// capture.jsonl:6 — the detached command, plain JSON.
		{"command", "command_detached.json", daemon.CommandResponse{Command: goldenCommand()}},
		{"stdin", "stdin.json", daemon.CommandStdinResponse{
			Command:      goldenCommand(),
			BytesWritten: 0,
		}},
		// capture.jsonl:26 is {"sandboxes":[],"pagination":{"count":0,"next":null}}.
		{"list", "list_sandboxes.json", daemon.SandboxListResponse{
			Sandboxes:  []daemon.SandboxDTO{},
			Pagination: daemon.CursorPagination{Count: 0, Next: nil},
		}},
		{"stop", "stop_session.json", daemon.SessionResponse{Session: goldenStoppedSession()}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want, err := os.ReadFile(filepath.Join("..", "testdata", tc.file))
			if err != nil {
				t.Fatalf("read fixture: %v", err)
			}
			got, err := json.Marshal(tc.got)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if !bytes.Equal(got, bytes.TrimRight(want, "\n")) {
				t.Errorf("%s mismatch\n got: %s\nwant: %s", tc.file, got, bytes.TrimRight(want, "\n"))
				if !json.Valid(got) {
					t.Errorf("marshalled DTO is not valid JSON")
				}
			}
		})
	}
}

// TestRenderingIsStable guards the one property the goldens depend on: field
// order follows declaration order, so the fixtures do not churn.
func TestRenderingIsStable(t *testing.T) {
	var a, b []byte
	a, _ = json.Marshal(goldenSandbox())
	b, _ = json.Marshal(goldenSandbox())
	if !bytes.Equal(a, b) {
		t.Errorf("sandbox rendering is not stable: %s vs %s", a, b)
	}
	if !bytes.HasPrefix(a, []byte(`{"name":`)) {
		t.Errorf("sandbox rendering starts with %s, want name first", a)
	}
}

// --- fixtures --------------------------------------------------------------

const (
	goldenName   = "golden-sandbox"
	goldenSessID = "sess_golden"
	goldenCmdID  = "cmd_detached"
	// One fixed instant, in milliseconds as the SDK's z.number() expects.
	goldenTime = 1700000000000
)

func goldenSandbox() daemon.SandboxDTO {
	return daemon.SandboxDTO{
		Name: goldenName, Persistent: false, CreatedAt: goldenTime,
		UpdatedAt: goldenTime, CurrentSessionID: goldenSessID, Status: "running",
	}
}

func goldenSession() daemon.SessionDTO {
	return daemon.SessionDTO{
		ID: goldenSessID, Memory: 4096, VCPUs: 2, Region: "iad1", Timeout: 60000,
		Status: "running", RequestedAt: goldenTime, CreatedAt: goldenTime,
		Cwd: "/vercel/sandbox", UpdatedAt: goldenTime,
	}
}

func goldenStoppedSession() daemon.SessionDTO {
	s := goldenSession()
	s.Status = "stopped"
	return s
}

func goldenCommand() daemon.CommandDTO {
	// exitCode null: this is a still-running command, the shape
	// capture.jsonl:6 and :16 show. The finished form (a number) is covered by
	// TestCommandKeyIsNameNotCommand.
	return daemon.CommandDTO{
		ID: goldenCmdID, Name: "sleep", Args: []string{"1"},
		Cwd: "/vercel/sandbox", SessionID: goldenSessID, ExitCode: nil, StartedAt: goldenTime,
	}
}

// --- helpers ---------------------------------------------------------------

func emittedKeys(t *testing.T, v any) map[string]bool {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal %T: %v", v, err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("%T is not a JSON object: %s", v, raw)
	}
	keys := make(map[string]bool, len(m))
	for k := range m {
		keys[k] = true
	}
	return keys
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

func ptr[T any](v T) *T { return &v }
