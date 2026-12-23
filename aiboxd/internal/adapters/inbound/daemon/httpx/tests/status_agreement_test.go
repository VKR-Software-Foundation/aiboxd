package tests

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/snapshot"
)

// TestErrorStatusAgreesWithStatusForCode pins the invariant that ErrorStatus
// never invents a status independently of StatusForCode: for every input the
// status it returns is StatusForCode of the code it returns. Two tables for one
// fact agree silently until one is edited; this makes the dispatcher's sentinel
// arms fail the moment they disagree with the single table.
//
// ErrSandboxStopped has no arm in ErrorStatus (the routes map it before the
// dispatcher sees it); it is included so the default arm is covered too, and
// still has to agree with StatusForCode.
func TestErrorStatusAgreesWithStatusForCode(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		wantCode string
	}{
		{"stopping", sandbox.ErrSandboxStopping, httpx.CodeSandboxStopping},
		{"snapshotting", sandbox.ErrSandboxSnapshotting, httpx.CodeSandboxSnapshotting},
		{"failed", sandbox.ErrSandboxFailed, httpx.CodeSandboxNotReady},
		{"snapshot not found", snapshot.ErrSnapshotNotFound, httpx.CodeSnapshotNotFound},
		{"not resumable", sandbox.ErrSandboxNotResumable, httpx.CodeSandboxNotResumable},
		{"machine not found", sandbox.ErrMachineNotFound, httpx.CodeSandboxNotReady},
		{"sandbox exists", sandbox.ErrSandboxExists, httpx.CodeSandboxExists},
		{"wrapped stopping", fmt.Errorf("wrap: %w", sandbox.ErrSandboxStopping), httpx.CodeSandboxStopping},
		{"stopped without dispatcher arm", sandbox.ErrSandboxStopped, httpx.CodeInternal},
		{"nil error", nil, httpx.CodeInternal},
		{"unmapped error", errors.New("boom"), httpx.CodeInternal},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, body := httpx.ErrorStatus(tc.err)
			if body.Err.Code != tc.wantCode {
				t.Fatalf("error.code = %q, want %q", body.Err.Code, tc.wantCode)
			}
			if want := httpx.StatusForCode(body.Err.Code); status != want {
				t.Errorf("status = %d, want StatusForCode(%q) = %d", status, body.Err.Code, want)
			}
		})
	}
}

// TestErrorStatusKeepsMappedStatusFirst: an already-mapped APIError must keep
// its code and acquire its status from StatusForCode, which is why the
// errors.As branch precedes the sentinel arms.
func TestErrorStatusKeepsMappedStatusFirst(t *testing.T) {
	in := &httpx.APIError{Err: httpx.ErrorBody{Code: httpx.CodeSandboxStopped, Message: "gone"}}
	status, body := httpx.ErrorStatus(in)
	if status != http.StatusGone {
		t.Errorf("status = %d, want %d", status, http.StatusGone)
	}
	if body != in {
		t.Errorf("body = %v, want the original APIError", body)
	}
}
