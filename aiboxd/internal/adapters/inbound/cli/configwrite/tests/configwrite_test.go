package configwrite_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/configwrite"
	installopts "aiboxd/internal/adapters/outbound/host/install/options"
)

// validConfig is a config file the validator accepts as written.
const validConfig = `backend = "fake"
http = "127.0.0.1:8081"
max-sandboxes = 4
chroot-base = "/var/lib/aiboxd/jail"

[log]
file = "/var/log/aiboxd/aiboxd.log"
`

// validConfigWithDNS is validConfig plus a dns array, so a set on dns has a line
// to rewrite above the [log] table.
const validConfigWithDNS = `backend = "fake"
http = "127.0.0.1:8081"
max-sandboxes = 4
chroot-base = "/var/lib/aiboxd/jail"
dns = ["192.0.2.1"]

[log]
file = "/var/log/aiboxd/aiboxd.log"
`

// writeConfig writes body to path with mode 0644 and returns the path.
func writeConfig(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

// read returns the file's bytes.
func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	return string(b)
}

// fixture records the systemctl calls the command makes.
//
// It is the systemd seam, so a test that asserts a reload happened asserts on
// got, and a test that asserts NO reload happened asserts got is empty.
type fixture struct {
	ops *installopts.Opts
	got [][]string
}

func newFixture() *fixture {
	f := &fixture{ops: &installopts.Opts{}}
	f.ops.Systemd = func(args ...string) error {
		f.got = append(f.got, append([]string(nil), args...))
		return nil
	}
	return f
}

// run invokes the command with the fixture's systemd seam.
func (f *fixture) run(args ...string) (stdout, stderr string, code int) {
	var out, errb bytes.Buffer
	code = configwrite.RunWith(args, &out, &errb, f.ops)
	return out.String(), errb.String(), code
}

// run is the no-seam form, for tests that never touch systemctl.
func run(args ...string) (stdout, stderr string, code int) {
	var out, errb bytes.Buffer
	code = configwrite.Run(args, &out, &errb)
	return out.String(), errb.String(), code
}

func TestGetExisting(t *testing.T) {
	path := writeConfig(t, validConfig)
	out, stderr, code := run("-config", path, "get", "http")
	if code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%s", code, stderr)
	}
	if got, want := out, "127.0.0.1:8081\n"; got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}
}

func TestGetMissing(t *testing.T) {
	path := writeConfig(t, validConfig)
	out, stderr, code := run("-config", path, "get", "dns")
	if code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	if out != "" {
		t.Errorf("stdout = %q, want empty", out)
	}
	if !strings.Contains(stderr, "dns") || !strings.Contains(stderr, "not set") {
		t.Errorf("stderr = %q, want a not-set message naming dns", stderr)
	}
}

func TestSetExistingKeepsRestOfFile(t *testing.T) {
	path := writeConfig(t, validConfig)
	_, stderr, code := run("-config", path, "set", "http", "127.0.0.1:9090")
	if code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%s", code, stderr)
	}
	want := strings.Replace(validConfig, `http = "127.0.0.1:8081"`, `http = "127.0.0.1:9090"`, 1)
	if got := read(t, path); got != want {
		t.Errorf("body = %q, want %q", got, want)
	}
}

func TestSetPreservesCRLF(t *testing.T) {
	crlf := strings.ReplaceAll(validConfig, "\n", "\r\n")
	path := writeConfig(t, crlf)
	if _, stderr, code := run("-config", path, "set", "max-sandboxes", "8"); code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%s", code, stderr)
	}
	got := read(t, path)
	if strings.Contains(strings.ReplaceAll(got, "\r\n", ""), "\n") {
		t.Errorf("body contains a bare LF after a CRLF set: %q", got)
	}
	if !strings.Contains(got, "max-sandboxes = 8\r\n") {
		t.Errorf("body = %q, want the new value on a CRLF line", got)
	}
}

func TestSetPreservesValueQuoteStyle(t *testing.T) {
	// A quoted value stays quoted; an unquoted integer stays unquoted.
	body := "backend = \"fake\"\nhttp = \"127.0.0.1:8081\"\nmax-sandboxes = 4\n"
	path := writeConfig(t, body)
	if _, stderr, code := run("-config", path, "set", "http", "127.0.0.1:9091"); code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%s", code, stderr)
	}
	if _, stderr, code := run("-config", path, "set", "max-sandboxes", "8"); code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%s", code, stderr)
	}
	want := "backend = \"fake\"\nhttp = \"127.0.0.1:9091\"\nmax-sandboxes = 8\n"
	if got := read(t, path); got != want {
		t.Errorf("body = %q, want %q", got, want)
	}
}

func TestSetWrongTypeRefused(t *testing.T) {
	path := writeConfig(t, validConfig)
	before := read(t, path)
	_, stderr, code := run("-config", path, "set", "max-sandboxes", "not-a-number")
	if code != 1 {
		t.Fatalf("exit = %d, want 1; stderr=%s", code, stderr)
	}
	if got := read(t, path); got != before {
		t.Errorf("file changed after a refused value: %q", got)
	}
	if !strings.Contains(stderr, "max-sandboxes") {
		t.Errorf("stderr = %q, want the offending key named", stderr)
	}
}

func TestUnset(t *testing.T) {
	path := writeConfig(t, "backend = \"fake\"\nmax-sandboxes = 4\n")
	if _, stderr, code := run("-config", path, "unset", "max-sandboxes"); code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%s", code, stderr)
	}
	want := "backend = \"fake\"\n"
	if got := read(t, path); got != want {
		t.Errorf("body = %q, want %q", got, want)
	}
	if _, _, code := run("-config", path, "get", "max-sandboxes"); code != 1 {
		t.Errorf("get after unset exit = %d, want 1", code)
	}
}

func TestNonexistentFileRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent.toml")
	_, stderr, code := run("-config", path, "set", "http", "127.0.0.1:9090")
	if code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("file was created; stat err = %v", err)
	}
	if !strings.Contains(stderr, "does not exist") {
		t.Errorf("stderr = %q, want an explicit refusal", stderr)
	}
}

func TestJSONShape(t *testing.T) {
	path := writeConfig(t, validConfig)
	out, stderr, code := run("-config", path, "set", "-json", "max-sandboxes", "8")
	if code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%s", code, stderr)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("stdout is not JSON: %v (%q)", err, out)
	}
	want := map[string]any{
		"key":      "max-sandboxes",
		"value":    "8",
		"previous": "4",
		"changed":  true,
		"reload":   "reload will apply",
	}
	for k, v := range want {
		if doc[k] != v {
			t.Errorf("%s = %v, want %v", k, doc[k], v)
		}
	}
	if len(doc) != len(want) {
		t.Errorf("json has %d keys (%v), want %d", len(doc), doc, len(want))
	}
}

// TestReloadInvokesSystemctlOnce: -reload on a reloadable key makes EXACTLY one
// systemctl call, and it is the daemon's own SIGHUP — `systemctl kill -HUP
// aiboxd.service` — not `daemon-reload`, which only re-reads unit files and
// never reaches the running process.
func TestReloadInvokesSystemctlOnce(t *testing.T) {
	path := writeConfig(t, validConfig)
	f := newFixture()
	_, stderr, code := f.run("-config", path, "set", "-reload", "max-sandboxes", "8")
	if code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%s", code, stderr)
	}
	if len(f.got) != 1 {
		t.Fatalf("systemctl calls = %d (%v), want exactly 1", len(f.got), f.got)
	}
	got := strings.Join(f.got[0], " ")
	want := "kill -HUP aiboxd.service"
	if got != want {
		t.Errorf("systemctl args = %q, want %q", got, want)
	}
	if _, _, code := run("-config", path, "get", "max-sandboxes"); code != 0 {
		t.Errorf("get after reloaded set exit = %d, want 0", code)
	}
}

func TestReloadLinePerClass(t *testing.T) {
	for _, tc := range []struct {
		key, value, want string
	}{
		{"max-sandboxes", "8", "reload will apply"},
		{"backend", "real", "restart required"},
		{"http", "127.0.0.1:9099", "restart required"},
		{"dns", `["192.0.2.53"]`, "reload will apply"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			path := writeConfig(t, validConfigWithDNS)
			f := newFixture()
			out, stderr, code := f.run("-config", path, "set", tc.key, tc.value)
			if code != 0 {
				t.Fatalf("exit = %d, want 0; stderr=%s", code, stderr)
			}
			if !strings.Contains(out, tc.want) {
				t.Errorf("stdout = %q, want %q", out, tc.want)
			}
			if len(f.got) != 0 {
				t.Errorf("systemctl called without -reload: %v", f.got)
			}
		})
	}
}

// TestUsageAndVerbHelp: there is no top-level `config-write` command any more;
// the verbs live under `aiboxd config`, and each verb answers -h with its OWN
// page — `aiboxd config set -h` documents set, not the group.
func TestUsageAndVerbHelp(t *testing.T) {
	for _, verb := range []string{"set", "get", "unset", "keys"} {
		out, _, code := run(verb, "-h")
		if code != 0 {
			t.Errorf("%s -h exit = %d, want 0", verb, code)
			continue
		}
		if !strings.Contains(out, "aiboxd config "+verb) {
			t.Errorf("%s -h did not print the verb's own page:\n%s", verb, out)
		}
		if strings.Contains(out, "config-write") {
			t.Errorf("%s -h still names the removed command:\n%s", verb, out)
		}
	}
	// set's page documents -reload; the read verbs' pages do not.
	if out, _, _ := run("set", "-h"); !strings.Contains(out, "-reload") {
		t.Errorf("set -h does not document -reload:\n%s", out)
	}
	for _, verb := range []string{"get", "unset", "keys"} {
		if out, _, _ := run(verb, "-h"); strings.Contains(out, "-reload") {
			t.Errorf("%s -h documents -reload, which %s does not accept:\n%s", verb, verb, out)
		}
	}
}

// TestNoVerbIsAUsageError: configwrite is the VERBS' half only. A bare call and
// an unknown verb are usage errors here — bare `aiboxd config` is the validator,
// and configcmd's router never routes it to this package, so the hint no longer
// claims the command "needs a verb".
func TestNoVerbIsAUsageError(t *testing.T) {
	_, stderr, code := run()
	if code != 2 {
		t.Fatalf("exit = %d, want 2", code)
	}
	if !strings.Contains(stderr, "unknown verb") {
		t.Errorf("stderr = %q, want the unknown-verb refusal", stderr)
	}
	if _, _, code := run("bogus"); code != 2 {
		t.Errorf("unknown verb exit = %d, want 2", code)
	}
}

func TestVerbArityAndFlagsAreUsageErrors(t *testing.T) {
	path := writeConfig(t, validConfig)
	for _, args := range [][]string{
		{"-config", path, "set", "http"},
		{"-config", path, "set", "http", "a", "b"},
		{"-config", path, "get"},
		{"-config", path, "unset"},
		{"-config", path, "keys", "extra"},
		{"-config", path, "set", "-nope", "http", "x"},
		{"-config", path, "get", "-json", "http"},
		{"-config", path, "set", "-json=maybe", "http", "x"},
	} {
		if _, _, code := run(args...); code != 2 {
			t.Errorf("%v exit = %d, want 2", args, code)
		}
	}
}

func TestUnknownKeyRefused(t *testing.T) {
	path := writeConfig(t, validConfig)
	before := read(t, path)
	if _, _, code := run("-config", path, "set", "not-a-key", "x"); code != 2 {
		t.Errorf("exit = %d, want 2", code)
	}
	if got := read(t, path); got != before {
		t.Errorf("file changed after an unknown key: %q", got)
	}
}

func TestSetMissingKeyRefused(t *testing.T) {
	path := writeConfig(t, validConfig)
	_, stderr, code := run("-config", path, "set", "netns-dir", "/run/netns")
	if code != 1 {
		t.Fatalf("exit = %d, want 1; stderr=%s", code, stderr)
	}
	if !strings.Contains(stderr, "never adds one") {
		t.Errorf("stderr = %q, want the refusal to say it never inserts", stderr)
	}
}

func TestUnsetMissingKeyAndGetNonexistentFile(t *testing.T) {
	path := writeConfig(t, validConfig)
	if _, _, code := run("-config", path, "unset", "dns"); code != 1 {
		t.Errorf("unset of an absent key exit = %d, want 1", code)
	}
	if _, _, code := run("-config", path, "keys", "extra"); code != 2 {
		t.Errorf("keys with an argument exit = %d, want 2", code)
	}
	absent := filepath.Join(t.TempDir(), "absent.toml")
	for _, verb := range []string{"get", "unset", "keys"} {
		args := []string{"-config", absent, verb}
		if verb != "keys" {
			args = append(args, "http")
		}
		_, stderr, code := run(args...)
		if code != 1 {
			t.Errorf("%s on a missing file exit = %d, want 1", verb, code)
		}
		if !strings.Contains(stderr, "does not exist") {
			t.Errorf("%s stderr = %q, want a missing-file refusal", verb, stderr)
		}
	}
}

func TestReloadOnRestartKeyDoesNotCallSystemctl(t *testing.T) {
	path := writeConfig(t, validConfig)
	f := newFixture()
	_, stderr, code := f.run("-config", path, "set", "-reload", "http", "127.0.0.1:9099")
	if code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%s", code, stderr)
	}
	if len(f.got) != 0 {
		t.Errorf("systemctl called for a restart-only key: %v", f.got)
	}
	if !strings.Contains(stderr, "needs a restart") || !strings.Contains(stderr, "max-sandboxes") {
		t.Errorf("stderr = %q, want a restart notice naming the reloadable keys", stderr)
	}
}

func TestNoopSetDoesNotRewrite(t *testing.T) {
	path := writeConfig(t, validConfig)
	if _, stderr, code := run("-config", path, "set", "max-sandboxes", "4"); code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%s", code, stderr)
	}
	if got := read(t, path); got != validConfig {
		t.Errorf("body = %q, want it unchanged", got)
	}
}

func TestRunWithNilOpts(t *testing.T) {
	path := writeConfig(t, validConfig)
	var out, errb bytes.Buffer
	if code := configwrite.RunWith([]string{"-config", path, "get", "http"}, &out, &errb, nil); code != 0 {
		t.Errorf("exit = %d, want 0; stderr=%s", code, errb.String())
	}
}

func TestClassOf(t *testing.T) {
	for key, want := range map[string]string{
		"max-sandboxes": "reload will apply",
		"vmm-uid":       "restart required",
		"mem":           "restart required",
		// The firewall frontend is read when the egress runner is built, like
		// netns-dir: a reload cannot re-point it, so `config set` must say a
		// restart is needed rather than promising a reload.
		"firewall-backend": "restart required",
	} {
		if got := configwrite.ClassOf(key).String(); got != want {
			t.Errorf("ClassOf(%q) = %q, want %q", key, got, want)
		}
	}
}

func TestKeys(t *testing.T) {
	path := writeConfig(t, validConfig)
	out, stderr, code := run("-config", path, "keys")
	if code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%s", code, stderr)
	}
	for _, key := range []string{"backend", "http", "max-sandboxes", "chroot-base"} {
		if !strings.Contains(out, key) {
			t.Errorf("keys output %q is missing %q", out, key)
		}
	}
}

// readonlyDir builds a config 0644 inside a directory chmodded 0555: the file is
// writable, the directory is not. That is the installed host's shape - root owns
// /etc/aiboxd, a group member may write config.toml - and it is what made
// `config set` fail with a permission error on a temp file.
//
// It skips as uid 0: root ignores directory permissions, so every assertion here
// would pass vacuously and the regression would go unnoticed.
func readonlyDir(t *testing.T, body string) string {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("skipping as uid 0: root ignores directory permissions, so the " +
			"read-only-directory case would pass vacuously without proving the fix")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatalf("chmod file: %v", err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatalf("chmod dir: %v", err)
	}
	// t.TempDir's cleanup chmods nothing, so restore write permission for it.
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	return path
}

// TestSetInReadonlyDirectory is the regression: a config file the caller may
// write, in a directory they may not. Neither validating the candidate nor
// writing it may need to create anything in that directory.
func TestSetInReadonlyDirectory(t *testing.T) {
	path := readonlyDir(t, validConfig)
	_, stderr, code := run("-config", path, "set", "http", "127.0.0.1:9999")
	if code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%s", code, stderr)
	}
	want := strings.Replace(validConfig, `http = "127.0.0.1:8081"`, `http = "127.0.0.1:9999"`, 1)
	if got := read(t, path); got != want {
		t.Errorf("body = %q, want %q", got, want)
	}
}

// TestSetKeepsModeAndOwner: the write goes to the file's own inode, so neither
// its mode nor its owner may change.
func TestSetKeepsModeAndOwner(t *testing.T) {
	path := writeConfig(t, validConfig)
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat before: %v", err)
	}
	if _, stderr, code := run("-config", path, "set", "http", "127.0.0.1:9090"); code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%s", code, stderr)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat after: %v", err)
	}
	if got, want := after.Mode().Perm(), os.FileMode(0o640); got != want {
		t.Errorf("mode = %v, want %v", got, want)
	}
	if !os.SameFile(before, after) {
		t.Errorf("the file was replaced by a new inode; the in-place write must keep it")
	}
}

// TestRefusedValueLeavesFileByteIdenticalInReadonlyDirectory: validate-before-write
// still holds now that validation reads no file, and the refusal happens before
// the real file is opened for writing.
func TestRefusedValueLeavesFileByteIdenticalInReadonlyDirectory(t *testing.T) {
	path := readonlyDir(t, validConfig)
	before := read(t, path)
	_, stderr, code := run("-config", path, "set", "max-sandboxes", "not-a-number")
	if code != 1 {
		t.Fatalf("exit = %d, want 1; stderr=%s", code, stderr)
	}
	if !strings.Contains(stderr, "refused") || !strings.Contains(stderr, "max-sandboxes") {
		t.Errorf("stderr = %q, want a refusal naming max-sandboxes", stderr)
	}
	if got := read(t, path); got != before {
		t.Errorf("file changed after a refused value: %q", got)
	}
}

// TestUnsetInReadonlyDirectory: unset shares the same validate-then-write path,
// so it must work for a group member too.
func TestUnsetInReadonlyDirectory(t *testing.T) {
	path := readonlyDir(t, "backend = \"fake\"\nmax-sandboxes = 4\n")
	_, stderr, code := run("-config", path, "unset", "max-sandboxes")
	if code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%s", code, stderr)
	}
	if got, want := read(t, path), "backend = \"fake\"\n"; got != want {
		t.Errorf("body = %q, want %q", got, want)
	}
}
