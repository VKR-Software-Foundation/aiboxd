package statuscmd

// This file is the TEST SEAM for status's lock probe: the few observations a
// test in statuscmd/tests needs to ask the unexported classifiers directly.
//
// It exists because statuscmd is a subpackage of the cli slice root, so the
// repo-wide layout guard does not allow a white-box export_*_test.go here.
// Nothing in production calls it.

// LockProbeResult is probeLock's observable outcome for a test.
type LockProbeResult struct {
	State       string
	PID         int
	UnknownUID  bool
	Description string
}

func lockProbeResult(s lockState) LockProbeResult {
	return LockProbeResult{
		State:       lockStateName(s.state),
		PID:         s.pid,
		UnknownUID:  s.unknownUID,
		Description: s.describe(),
	}
}

func lockStateName(s lockStatus) string {
	switch s {
	case lockHeld:
		return "held"
	case lockStale:
		return "stale"
	}
	return "absent"
}

// ProbeLockForTest runs probeLock on path.
func ProbeLockForTest(path string) LockProbeResult {
	return lockProbeResult(probeLock(path))
}

// SetTestProcRootForTest points the lock-holder lookup at a test's own fake
// proc tree and returns a func that restores the previous root. An empty root
// restores the default /proc.
func SetTestProcRootForTest(root string) func() {
	if root == "" {
		root = "/proc"
	}
	procRootMu.Lock()
	prev := procRoot
	procRoot = root
	procRootMu.Unlock()
	return func() {
		procRootMu.Lock()
		procRoot = prev
		procRootMu.Unlock()
	}
}

// ClassifyLockOpenErrorForTest classifies an open error.
func ClassifyLockOpenErrorForTest(err error) LockProbeResult {
	return lockProbeResult(classifyLockOpenError(err))
}

// ClassifyFlockErrorForTest classifies a flock error.
func ClassifyFlockErrorForTest(err error, path string) LockProbeResult {
	return lockProbeResult(classifyFlockError(err, path))
}
