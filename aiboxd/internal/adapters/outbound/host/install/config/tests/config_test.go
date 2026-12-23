package tests

import (
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/host/install/config"
)

func TestRewriteKeyReplacesTopLevelValue(t *testing.T) {
	body := "# comment\nbackend = \"fake\"\n\n[log]\nfile = \"x\"\n"
	got, changed := config.RewriteKey(body, "backend", "real")
	if !changed {
		t.Fatal("RewriteKey reported no change for a present top-level key")
	}
	want := "# comment\nbackend = \"real\"\n\n[log]\nfile = \"x\"\n"
	if got != want {
		t.Errorf("RewriteKey body = %q, want %q", got, want)
	}
}

func TestRewriteKeyLeavesAbsentKeyAlone(t *testing.T) {
	body := "backend = \"fake\"\n"
	got, changed := config.RewriteKey(body, "assets-dir", "/state/assets")
	if changed {
		t.Fatal("RewriteKey reported a change for an absent key")
	}
	if got != body {
		t.Errorf("RewriteKey body = %q, want unchanged %q", got, body)
	}
}

func TestRewriteKeyPreservesQuoteStyle(t *testing.T) {
	body := "backend = 'fake'\n"
	got, changed := config.RewriteKey(body, "backend", "real")
	if !changed {
		t.Fatal("RewriteKey reported no change")
	}
	if want := "backend = 'real'\n"; got != want {
		t.Errorf("RewriteKey body = %q, want %q", got, want)
	}
}

// TestRewriteKeyQuotesEmptyStringValueAndLeavesIntUnquoted pins M3: an empty
// string value must be quoted, while an integer key stays bare.
func TestRewriteKeyQuotesEmptyStringValueAndLeavesIntUnquoted(t *testing.T) {
	got, changed := config.RewriteKey("backend =\n", "backend", "real")
	if !changed {
		t.Fatal("RewriteKey reported no change for an empty string value")
	}
	if want := "backend = \"real\"\n"; got != want {
		t.Errorf("RewriteKey body = %q, want %q", got, want)
	}

	got, changed = config.RewriteKey("max-sandboxes = 8\n", "max-sandboxes", "16")
	if !changed {
		t.Fatal("RewriteKey reported no change for an int key")
	}
	if want := "max-sandboxes = 16\n"; got != want {
		t.Errorf("RewriteKey body = %q, want %q", got, want)
	}

	got, changed = config.RewriteKey("max-sandboxes =\n", "max-sandboxes", "16")
	if !changed {
		t.Fatal("RewriteKey reported no change for an empty int value")
	}
	if want := "max-sandboxes = 16\n"; got != want {
		t.Errorf("RewriteKey body = %q, want %q", got, want)
	}
}

// TestRewriteKeyRewritesQuotedKeyInPlace pins M2: a quoted key is matched
// without being duplicated.
func TestRewriteKeyRewritesQuotedKeyInPlace(t *testing.T) {
	body := "\"backend\" = \"fake\"\n"
	got, changed := config.RewriteExistingConfig(body, "/old/assets", "/new/assets", "real", true)
	if !changed {
		t.Fatal("RewriteExistingConfig reported no change for a quoted key")
	}
	if want := "\"backend\" = \"real\"\n"; got != want {
		t.Errorf("RewriteExistingConfig body = %q, want %q", got, want)
	}
	if strings.Count(got, "backend") != 1 {
		t.Errorf("RewriteExistingConfig duplicated the backend key:\n%s", got)
	}
}

// TestRewriteKeyFindsKeyAfterMultilineArray pins M4: an array continuation
// line starting with '[' is not a table header.
func TestRewriteKeyFindsKeyAfterMultilineArray(t *testing.T) {
	body := "dns = [\n  [\"192.0.2.53\"],\n]\nbackend = \"fake\"\n"
	got, changed := config.RewriteKey(body, "backend", "real")
	if !changed {
		t.Fatal("RewriteKey reported no change after a multi-line array")
	}
	if want := "dns = [\n  [\"192.0.2.53\"],\n]\nbackend = \"real\"\n"; got != want {
		t.Errorf("RewriteKey body = %q, want %q", got, want)
	}
}

// TestRewriteKeyIgnoresKeyUnderTableHeader pins M4's other half: a real
// [log] header still ends top-level matching.
func TestRewriteKeyIgnoresKeyUnderTableHeader(t *testing.T) {
	body := "[log]\nbackend = \"fake\"\n"
	got, changed := config.RewriteKey(body, "backend", "real")
	if changed {
		t.Fatalf("RewriteKey changed a key under [log]: %q", got)
	}
	if got != body {
		t.Errorf("RewriteKey body = %q, want unchanged %q", got, body)
	}
}

// TestRewriteKeyHandlesEscapedQuoteInValue pins M5: the closing quote scan
// must skip a backslash-escaped quote.
func TestRewriteKeyHandlesEscapedQuoteInValue(t *testing.T) {
	body := "backend = \"fa\\\"ke\"\n"
	got, changed := config.RewriteKey(body, "backend", "real")
	if !changed {
		t.Fatal("RewriteKey reported no change for a value with an escaped quote")
	}
	if want := "backend = \"real\"\n"; got != want {
		t.Errorf("RewriteKey body = %q, want %q", got, want)
	}
}

// TestRewriteExistingConfigPreservesCRLF pins M1: rewriting a CRLF file keeps
// CRLF endings and still matches the old value.
func TestRewriteExistingConfigPreservesCRLF(t *testing.T) {
	t.Run("rewrite", func(t *testing.T) {
		body := "backend = \"fake\"\r\nassets-dir = /old/assets\r\n# keep\r\n"
		got, changed := config.RewriteExistingConfig(body, "/old/assets", "/new/assets", "real", true)
		if !changed {
			t.Fatal("RewriteExistingConfig reported no change in a CRLF file")
		}
		want := "backend = \"real\"\r\nassets-dir = \"/new/assets\"\r\n# keep\r\n"
		if got != want {
			t.Errorf("RewriteExistingConfig body = %q, want %q", got, want)
		}
	})
	t.Run("insert", func(t *testing.T) {
		body := "http = \"127.0.0.1:8081\"\r\n"
		got, changed := config.RewriteExistingConfig(body, "/old/assets", "/new/assets", "real", true)
		if !changed {
			t.Fatal("RewriteExistingConfig reported no change when inserting into a CRLF file")
		}
		want := "backend = \"real\"\r\nhttp = \"127.0.0.1:8081\"\r\n"
		if got != want {
			t.Errorf("RewriteExistingConfig body = %q, want %q", got, want)
		}
	})
}

// TestRewriteExistingConfigMatchesExtraOldAssetsDir pins M8 at the config
// layer: a previously recorded relocated prefix is matched as well.
func TestRewriteExistingConfigMatchesExtraOldAssetsDir(t *testing.T) {
	body := "assets-dir = \"/old/relocated/assets\"\n"
	got, changed := config.RewriteExistingConfig(
		body, "/usr/share/aiboxd/assets", "/new/relocated/assets", "fake", false, "/old/relocated/assets",
	)
	if !changed {
		t.Fatal("RewriteExistingConfig did not match the extra old assets-dir")
	}
	if want := "assets-dir = \"/new/relocated/assets\"\n"; got != want {
		t.Errorf("RewriteExistingConfig body = %q, want %q", got, want)
	}
}

func TestRewriteExistingConfigRewritesAssetsAndOptionalBackend(t *testing.T) {
	body := "backend = \"fake\"\nassets-dir = \"/usr/share/aiboxd/assets\"\n# keep\nother = \"1\"\n"
	got, changed := config.RewriteExistingConfig(body, "/usr/share/aiboxd/assets", "/state/assets", "real", true)
	if !changed {
		t.Fatal("RewriteExistingConfig reported no change")
	}
	for _, want := range []string{
		`backend = "real"`,
		`assets-dir = "/state/assets"`,
		"# keep",
		`other = "1"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("RewriteExistingConfig body missing %q:\n%s", want, got)
		}
	}

	got2, changed2 := config.RewriteExistingConfig(body, "/usr/share/aiboxd/assets", "/state/assets", "real", false)
	if !changed2 {
		t.Fatal("RewriteExistingConfig reported no change without backend rewrite")
	}
	if !strings.Contains(got2, `backend = "fake"`) {
		t.Errorf("RewriteExistingConfig changed backend when not asked:\n%s", got2)
	}
	if !strings.Contains(got2, `assets-dir = "/state/assets"`) {
		t.Errorf("RewriteExistingConfig did not rewrite assets-dir:\n%s", got2)
	}
}

func TestExampleWithPathsNamesActiveKeys(t *testing.T) {
	body := config.ExampleWithPaths("/assets", "/state", "/var/log/aiboxd.log", "real")
	for _, want := range []string{
		`backend = "real"`,
		`assets-dir = "/assets"`,
		`token-file = "/state/token"`,
		`file = "/var/log/aiboxd.log"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("ExampleWithPaths body missing %q", want)
		}
	}
}
