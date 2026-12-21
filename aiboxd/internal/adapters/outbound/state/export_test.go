package state

import (
	"sync"
	"testing"

	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/image"
)

func persistTestRecord(t *testing.T, id string) sandbox.Record {
	t.Helper()
	ref, err := image.ParseImageRef("alpine:3.20")
	if err != nil {
		t.Fatalf("ParseImageRef: %v", err)
	}
	return sandbox.Record{
		ID:           id,
		Image:        ref,
		MemoryMiB:    sandbox.MemoryMiB(256),
		VCPUs:        sandbox.VCPUs(1),
		State:        sandbox.StateStopped,
		SessionEpoch: 1,
	}
}

// TestPersistSerializesCollectionAndWrite pins that snapshot collection happens
// inside the persist lock: an older save that is still collecting must finish
// writing before a newer save collects and writes, so an older snapshot can
// never overwrite a newer manifest.
func TestPersistSerializesCollectionAndWrite(t *testing.T) {
	store := NewStore(t.TempDir())
	oldRec := persistTestRecord(t, "sb-old")
	newRec := persistTestRecord(t, "sb-new")

	collecting := make(chan struct{})
	release := make(chan struct{})
	var wg sync.WaitGroup
	var oldErr, newErr error

	wg.Add(1)
	go func() {
		defer wg.Done()
		oldErr = store.saveSandboxesFrom(func() []sandbox.Record {
			close(collecting)
			<-release
			return []sandbox.Record{oldRec}
		})
	}()
	<-collecting // the older save holds the persist lock while collecting

	wg.Add(1)
	go func() {
		defer wg.Done()
		newErr = store.saveSandboxesFrom(func() []sandbox.Record {
			return []sandbox.Record{newRec}
		})
	}()
	close(release)
	wg.Wait()
	if oldErr != nil || newErr != nil {
		t.Fatalf("persist errors = old %v, new %v", oldErr, newErr)
	}

	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(loaded.Sandboxes) != 1 || loaded.Sandboxes[0].ID != "sb-new" {
		t.Fatalf("persisted sandboxes = %+v, want the newer record sb-new", loaded.Sandboxes)
	}
}
