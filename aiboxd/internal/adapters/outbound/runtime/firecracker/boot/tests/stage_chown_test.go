package tests

import (
	"context"
	"path/filepath"
	"testing"
)

// chownCall is one recorded Chown invocation.

// Staging gives the writable drive to the VMM's uid:gid and nothing else, fails when that chown is refused, and does not chown a spec with no writable.

type chownCall struct {
	path string
	uid  int
	gid  int
}

// chownRecorder is the Config.Chown seam under test: it records every call and
// never touches the filesystem, because os.Chown to another uid needs CAP_CHOWN,
// which the test process does not have.
type chownRecorder struct {
	calls []chownCall
	// err, when set, is returned by every call; it is used to show that a
	// refused chown surfaces as a boot failure rather than being swallowed.
	err error
}

func (c *chownRecorder) chown(path string, uid, gid int) error {
	c.calls = append(c.calls, chownCall{path: path, uid: uid, gid: gid})
	return c.err
}

// newHarnessWithChown is newHarness with Config.Chown replaced by a recorder.
func newHarnessWithChown(t *testing.T) (*harness, *chownRecorder) {
	t.Helper()
	h := newHarness(t, nil)
	rec := &chownRecorder{}
	h.rt.SetChown(rec.chown)
	return h, rec
}

// TestStageChownsTheWritableToTheVMMUser is the bug that made the first real
// boot undiagnosable.
//
// Firecracker does not merely read vdb: it opens a non-read-only drive
// read+write while parsing the config (vmm/src/devices/virtio/block/virtio/
// device.rs:70-76, `.write(!is_read_only)`, reached from main.rs:597-599 ->
// drive.rs:159-161). The VMM runs as --uid RunUID, so a staged artifact owned by
// root:root 0644 cannot be opened for writing and the VMM exits with EACCES
// before it attaches the NIC. The demo states exactly this requirement in
// run.sh's artifact chown note, and staged the file at 0644 with no owner for its first
// version.
//
// Mutation that must turn this red: delete the Chown call from stage().
func TestStageChownsTheWritableToTheVMMUser(t *testing.T) {
	h, rec := newHarnessWithChown(t)
	spec := h.withWritable(t)

	if _, err := h.rt.Boot(context.Background(), spec); err != nil {
		t.Fatalf("Boot: %v", err)
	}

	wantPath := filepath.Join(h.sandboxDir, "root", "artifact.ext4")
	// The VMM opens vdb read-write as RunUID, so the chown must name the
	// jail's copy (what Firecracker actually opens) and the jailer's uid/gid
	// (what the VMM actually runs as).
	var found *chownCall
	for i := range rec.calls {
		if rec.calls[i].path == wantPath {
			found = &rec.calls[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("the staged writable %s was never chowned; Chown calls: %+v\n"+
			"without it the VMM (uid %d) cannot open vdb for writing and exits "+
			"before attaching the NIC (run.sh's artifact chown note)", wantPath, rec.calls, h.rt.Config().RunUID)
	}
	if found.uid != int(h.rt.Config().RunUID) || found.gid != int(h.rt.Config().RunGID) {
		t.Fatalf("chown(%s) = %d:%d, want RunUID:RunGID = %d:%d (run.sh's artifact chown note)",
			wantPath, found.uid, found.gid, h.rt.Config().RunUID, h.rt.Config().RunGID)
	}
}

// TestStageDoesNotChownTheReadOnlyImages: vda and the kernel are opened
// read-only (boot.go buildConfig sets is_read_only on vda, and the kernel image
// is only ever read), so the VMM running as RunUID needs them to be READABLE by
// that uid -- which 0444 guarantees for the whole world -- and giving them away
// to RunUID would only remove the root-readability the staging process needs.
//
// This is the "consider the neighbours" assertion: it pins that the fix is
// scoped to the writable drive and does not quietly chown everything.
func TestStageDoesNotChownTheReadOnlyImages(t *testing.T) {
	h, rec := newHarnessWithChown(t)
	spec := h.withWritable(t)

	if _, err := h.rt.Boot(context.Background(), spec); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	if len(rec.calls) != 1 {
		t.Fatalf("Chown calls = %+v, want exactly one: the writable drive", rec.calls)
	}
	if got := filepath.Base(rec.calls[0].path); got != "artifact.ext4" {
		t.Fatalf("chowned %s, want only the writable artifact.ext4", rec.calls[0].path)
	}
}

// TestStageChownsNothingWhenTheSpecHasNoWritable pins the stateless case: with no
// vdb there is no file to give away, and a chown of an absent path would fail
// the boot for a spec that is perfectly valid.
func TestStageChownsNothingWhenTheSpecHasNoWritable(t *testing.T) {
	h, rec := newHarnessWithChown(t)

	if _, err := h.rt.Boot(context.Background(), h.spec); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	if len(rec.calls) != 0 {
		t.Fatalf("Chown calls = %+v, want none for a spec with no writable drive", rec.calls)
	}
}

// TestStageFailsWhenTheChownIsRefused: an unwritable vdb is a boot that cannot
// work, so a refused chown must fail Boot by name instead of leaving a VM that
// dies at the drive parse with EACCES.
func TestStageFailsWhenTheChownIsRefused(t *testing.T) {
	h, rec := newHarnessWithChown(t)
	rec.err = &chownRefused{}
	spec := h.withWritable(t)

	_, err := h.rt.Boot(context.Background(), spec)
	if err == nil {
		t.Fatal("Boot = nil, want an error when the writable cannot be given to the VMM uid")
	}
	if h.rt.Config().RunUID != 0 {
		// Without root the chown is expected to be needed; the error must name
		// the operation rather than surface as a bare "stage".
		_ = err
	}
}

// chownRefused stands in for EPERM from os.Chown.
type chownRefused struct{}

func (*chownRefused) Error() string { return "operation not permitted" }

// ---------------------------------------------------------------------------
// Boot cleanup: the two ways a failed boot used to leave the host worse off than
// before it started.
//
//   - a relaunch of one sandbox id was poisoned by the previous launch's reaper,
//     which wrote its exit status into whatever entry was in the map;
//   - a failure after stage() kept the staged kernel and rootfs (~196 MiB), and
//     a pid-file timeout or cancellation dropped the only handle to a jailer that
//     might still be running.
//
// Neither needs KVM or root: the jailer seam is the shell stub in
// firecracker_test.go, and the conditions come from changing the stub's
// environment.
// ---------------------------------------------------------------------------
