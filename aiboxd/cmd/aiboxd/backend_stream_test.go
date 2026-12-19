package main

import (
	"testing"

	"aiboxd/internal/adapters/fake"
	"aiboxd/internal/adapters/kata"
	"aiboxd/internal/app"
	"aiboxd/internal/ports"
)

// The streamer selection is the same defect class as Runtime/Network/Agent/
// Artifacts, and it was the last port still wired unconditionally: main.go set
// Deps.Stream to newScriptedStreamer(rec) for EVERY backend, so -backend=real
// handed a real Firecracker VM a scripted double that ignores the command and
// answers "hello\n"/exit 0 then exit 7.
//
// That is worse than a failure. A canned success looks like a working real
// backend, so any "real backend works" claim made through this binary would
// have been false while the output appeared to confirm it.
//
// The selection lives in one function so it can be asserted without a VM: a
// real *kata.Agent cannot be constructed usefully here (it dials a vsock that
// only a booted guest serves, and this suite must not boot one).

// TestBackendFlagDefaultsToFake is also asserted in backend_flag_test.go; this
// file's selection test depends on it, so it is restated here at the point of
// use rather than silently assumed.
func TestStreamSelectionFollowsTheBackend(t *testing.T) {
	rec := fake.NewRecorder()

	t.Run("real selects the kata streamer, never the scripted fake", func(t *testing.T) {
		a := kata.NewAgent(0)
		got := selectStream(backendReal, rec, a)
		if got == nil {
			t.Fatal("selectStream(real) = nil; the command route needs a streamer")
		}
		if _, isFake := got.(*fake.Streamer); isFake {
			t.Fatalf("selectStream(real) returned the scripted fake (*fake.Streamer): every "+
				"command in a real guest would report canned output (%q then exit 7) instead "+
				"of the guest's, so a real run would look successful while proving nothing",
				"hello\\n")
		}
		if got != ports.ExecStreamer(a) {
			t.Errorf("selectStream(real) = %T, want the kata agent %p itself: kata.Agent "+
				"implements ports.ExecStreamer (kata/stream.go:15), and a separate object would "+
				"be a second dialler with its own exec counter", got, a)
		}
	})

	t.Run("fake selects the scripted streamer", func(t *testing.T) {
		got := selectStream(backendFake, rec, nil)
		s, isFake := got.(*fake.Streamer)
		if !isFake {
			t.Fatalf("selectStream(fake) = %T, want *fake.Streamer: the conformance driver "+
				"observes a 0 and a non-zero exit through the script", got)
		}
		if s.Rec != rec {
			t.Error("the fake streamer does not record on the shared recorder, so the demo's " +
				"boot order would lose its stream entries")
		}
	})

	t.Run("fake ignores a supplied real agent", func(t *testing.T) {
		// The fake backend must not accidentally use the real adapter just
		// because one was passed: the selection is by backend, not by what is
		// available.
		got := selectStream(backendFake, rec, kata.NewAgent(0))
		if _, isFake := got.(*fake.Streamer); !isFake {
			t.Fatalf("selectStream(fake, realAgent) = %T, want the scripted fake", got)
		}
	})
}

// TestRealBackendDoesNotUseTheScriptedStream names what the test above cannot
// prove, so nobody reads a green suite as a privileged-boot confirmation.
//
// It asserts the WIRING decision only: that -backend=real selects kata.Agent as
// ports.ExecStreamer. It does NOT prove that a command run in a real guest
// returns that guest's output — that needs a booted VM and is the operator's
// separate privileged run. What it does prove is that the binary can no longer
// answer a real command with the script.
func TestRealBackendDoesNotUseTheScriptedStream(t *testing.T) {
	got := selectStream(backendReal, fake.NewRecorder(), kata.NewAgent(0))
	if _, isFake := got.(*fake.Streamer); isFake {
		t.Fatal("-backend=real wires the scripted *fake.Streamer as Deps.Stream; a real " +
			"command would report \"hello\\n\"/exit 0 and then exit 7 regardless of what " +
			"the guest ran")
	}
	if _, isKata := got.(*kata.Agent); !isKata {
		t.Fatalf("selectStream(real) = %T, want *kata.Agent", got)
	}
}

// TestRunWiresTheStreamFromTheBackend closes the gap the selectStream tests
// leave open: they prove what selectStream RETURNS, not that run USES it.
//
// A mutation that kept the per-backend selection but then assigned
// newScriptedStreamer(rec) over it inside run would pass every test above while
// restoring the exact bug this task exists to fix, so the assertion has to be on
// run's own Deps.
//
// It cannot call run: run serves or creates a sandbox and would block on a
// signal. The setup it depends on is extracted into buildDeps, which run calls,
// and which is asserted here.
func TestRunWiresTheStreamFromTheBackend(t *testing.T) {
	t.Run("real", func(t *testing.T) {
		agent := kataNewAgent(0)
		deps := buildDeps(adapters{
			runtime:     fake.NewRuntime(fake.NewRecorder()),
			network:     fake.NewNetwork(fake.NewRecorder()),
			store:       fake.NewArtifactStore(fake.NewRecorder()),
			snapshots:   fake.NewSnapshotStore(fake.NewRecorder()),
			agent:       agent,
			streamAgent: agent,
		}, backendReal, app.NewRepo(), 0)
		got := deps.Stream
		if got == nil {
			t.Fatal("run's Deps.Stream is nil for -backend=real")
		}
		if _, isFake := got.(*fake.Streamer); isFake {
			t.Fatal("run wired the scripted *fake.Streamer for -backend=real: a guest command " +
				"would report canned output (\"hello\\n\"/exit 0, then exit 7) and look like " +
				"success. The common assignment before the switch is not enough — the " +
				"backend-specific value must be what reaches Deps.Stream")
		}
		if _, isKata := got.(*kata.Agent); !isKata {
			t.Fatalf("run's Deps.Stream = %T, want *kata.Agent", got)
		}
	})

	t.Run("fake", func(t *testing.T) {
		fakes := fakeAdapters()
		deps := buildDeps(fakes, backendFake, app.NewRepo(), 0)
		s, isFake := deps.Stream.(*fake.Streamer)
		if !isFake {
			t.Fatalf("run's Deps.Stream = %T for -backend=fake, want *fake.Streamer: the "+
				"conformance driver observes a 0 and a non-zero exit through the script",
				deps.Stream)
		}
		if s.Rec != fakes.recorder() {
			t.Error("the fake streamer does not record on the shared recorder")
		}
	})
}

// fakeAdapters is the in-memory adapter set ONE recorder shared by all four, which
// is what the fake backend wires: ordering assertions across adapters only work if
// every double appends to the same log.
func fakeAdapters() adapters {
	rec := fake.NewRecorder()
	return adapters{
		runtime:   fake.NewRuntime(rec),
		network:   fake.NewNetwork(rec),
		store:     fake.NewArtifactStore(rec),
		agent:     fake.NewAgent(rec),
		snapshots: fake.NewSnapshotStore(rec),
	}
}
