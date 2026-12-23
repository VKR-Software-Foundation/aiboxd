package daemonrun

import (
	"context"
	"fmt"
	"path/filepath"

	"aiboxd/internal/adapters/inbound/cli/backend"
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/outbound/state"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/session"
	"aiboxd/internal/domain/snapshot"
)

// loadPersistedState reads the state manifests under cacheDir/state and
// restores every record into repo, reg and the session catalogue. Running
// sandboxes are reconciled to Failed before they are stored; the persistence
// hooks are wired only after the restore so loading does not rewrite the
// manifests.
func loadPersistedState(cacheDir string, repo *sandbox.Repo, reg *snapshot.SnapshotRegistry, sessions *session.Catalogue, log func(string, ...any)) error {
	stateDir := filepath.Join(cacheDir, "state")
	if reg == nil {
		return fmt.Errorf("load persisted state under %s: snapshot registry is nil", stateDir)
	}
	store := state.NewStore(stateDir)
	loaded, err := store.Load()
	if err != nil {
		return fmt.Errorf("load persisted state under %s: %w", stateDir, err)
	}
	for _, rec := range loaded.Sandboxes {
		sb, err := sandbox.NewSandboxFromRecord(rec)
		if err != nil {
			return fmt.Errorf("restore sandbox %q: %w", rec.ID, err)
		}
		if err := sb.ReconcileAfterRestart(); err != nil {
			return fmt.Errorf("reconcile sandbox %q: %w", rec.ID, err)
		}
		repo.Put(sb)
	}
	if err := reg.Load(loaded.Snapshots); err != nil {
		return fmt.Errorf("restore snapshots: %w", err)
	}
	if sessions != nil {
		if err := sessions.Load(loaded.Sessions); err != nil {
			return fmt.Errorf("restore session history: %w", err)
		}
	}
	store.SetOnError(func(err error) {
		if log != nil {
			log("persist state: %v", err)
		}
	})
	store.Wire(repo, reg)
	if sessions != nil {
		store.WireSessions(sessions)
	}
	return nil
}

// RestoreAndSweep restores persisted state on the real backend and then runs
// the startup artifact sweep with the live sets this process now holds. On the
// fake backend persistence is skipped: the fake stays ephemeral. A restore
// error is returned BEFORE the sweep runs, because sweeping on a partial or
// corrupt view could delete disks a live record still names.
func RestoreAndSweep(ctx context.Context, opts *options.Options, repo *sandbox.Repo, reg *snapshot.SnapshotRegistry, sessions *session.Catalogue, sweepStore backend.SweepRecorder, log func(string, ...any)) error {
	if opts.Backend() == options.BackendReal {
		if err := loadPersistedState(opts.CacheDir(), repo, reg, sessions, log); err != nil {
			return err
		}
	}
	var liveSnapshots []string
	if reg != nil {
		ids, err := reg.Live()
		if err != nil {
			return fmt.Errorf("list live snapshots: %w", err)
		}
		liveSnapshots = ids
	}
	return backend.StartupArtifactSweep(ctx, sweepStore, repo.IDs(), liveSnapshots, log)
}
