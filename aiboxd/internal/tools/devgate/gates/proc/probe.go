package proc

import (
	"net/http"
	"time"
)

// ProbeAttempts is the poll's bound, and ProbeInterval its pacing. They are the
// Makefile's `{1..150}` and `sleep 0.1`: the bound is a COUNT, not a deadline,
// so a daemon that answers on probe 3 costs 200ms rather than a fixed wait.
const (
	ProbeAttempts = 150
	ProbeInterval = 100 * time.Millisecond
)

// probeURL sends one GET and returns the status code, or 0 when the request
// could not be made at all (connection refused, which is what a daemon still
// starting looks like). A body is never read: the question is only whether the
// route answers, and draining an unbounded body would let a misbehaving server
// hold the gate open.
func probeURL(client *http.Client, url, token string) int {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return 0
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return 0
	}
	resp.Body.Close()
	return resp.StatusCode
}

// pollReady asks url until it answers 200, at most ProbeAttempts times, and
// reports whether it ever did.
//
// alive is consulted BEFORE each probe: when it returns false the daemon has
// exited and there is nothing left to wait for, so the poll stops immediately
// and the caller can dump the log instead of burning the remaining ~15s.
func pollReady(client *http.Client, url, token string, alive func() bool,
	sleep func(time.Duration)) (ready bool, daemonDied bool) {
	for i := 0; i < ProbeAttempts; i++ {
		if alive != nil && !alive() {
			return false, true
		}
		if probeURL(client, url, token) == http.StatusOK {
			return true, false
		}
		sleep(ProbeInterval)
	}
	return false, false
}

// PollReady is pollReady for the tests, which need to drive the bound and the
// pacing without starting a daemon.
func PollReady(client *http.Client, url, token string, alive func() bool, sleep func(time.Duration)) (bool, bool) {
	return pollReady(client, url, token, alive, sleep)
}
