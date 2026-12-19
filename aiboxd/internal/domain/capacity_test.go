package domain

import (
	"errors"
	"fmt"
	"testing"
)

// TestNewMaxSandboxesRejectsNegative: -1 is not a limit, it is a typo. It is
// refused rather than read as "unlimited", because reading it that way would make
// the one value an operator most plausibly sets by mistake the one that removes
// the limit they asked for.
//
// MUTATION: accept any n -> red on the negative case.
func TestNewMaxSandboxesRejectsNegative(t *testing.T) {
	for _, n := range []int{-1, -2, -1000} {
		if _, err := NewMaxSandboxes(n); !errors.Is(err, ErrInvalidCapacity) {
			t.Errorf("NewMaxSandboxes(%d) error = %v, want ErrInvalidCapacity", n, err)
		}
	}
}

// TestMaxSandboxesZeroIsUnconfiguredAndLegal: 0 means "no admission limit was
// asked for". It is LEGAL and it is not a capacity: a limit of zero would admit
// nothing at all, which is never what an absent flag means.
//
// This is the live box's default, so the distinction is what makes the change
// inert until an operator sets a number.
//
// MUTATION: Configured() returns n >= 0 -> red, because 0 would claim a
// configured capacity the operator never set.
func TestMaxSandboxesZeroIsUnconfiguredAndLegal(t *testing.T) {
	m, err := NewMaxSandboxes(0)
	if err != nil {
		t.Fatalf("NewMaxSandboxes(0) = %v, want a legal value (0 is unconfigured)", err)
	}
	if m.Configured() {
		t.Fatalf("Configured() = true for 0; 0 means no limit was asked for")
	}
	// Unconfigured ADMITS everything: it is not a refusal, and a zero-capacity
	// reading would refuse every create on a box that set no flag.
	for _, current := range []int{0, 1, 1000, 1_000_000} {
		if !m.Admits(current) {
			t.Errorf("unconfigured Admits(%d) = false; an absent limit must not refuse", current)
		}
	}
}

// TestMaxSandboxesBoundary pins the N-1 / N edge: a sandbox may be created while
// n-1 (or fewer) are live, and refused once n are.
//
// The off-by-one here is the whole arithmetic of the feature, and it is the one
// thing a table test can state and prose cannot.
//
// MUTATION: Admits uses current > n -> red, because the Nth live sandbox would be
// admitted and a capacity of 3 would hold 4.
func TestMaxSandboxesBoundary(t *testing.T) {
	const n = 3
	m, err := NewMaxSandboxes(n)
	if err != nil {
		t.Fatalf("NewMaxSandboxes(%d): %v", n, err)
	}
	if !m.Configured() {
		t.Fatal("Configured() = false for a positive limit")
	}

	for current, want := range map[int]bool{
		0:       true,  // empty: room for n
		n - 1:   true,  // one slot left: the next create is the Nth
		n:       false, // full: the next create would be the n+1th
		n + 1:   false, // over capacity, which must stay refused
		1000000: false,
	} {
		if got := m.Admits(current); got != want {
			t.Errorf("MaxSandboxes(%d).Admits(%d) = %v, want %v", n, current, got, want)
		}
	}
}

// TestMaxSandboxesOneIsTheTightestConfiguredLimit: 1 is configured (not
// unconfigured) and admits only the empty box. It is the value the 503
// reproduction uses, so a bug that treats 1 as falsy would make that
// reproduction pass against no limit at all.
//
// MUTATION: Configured() reports n > 1 (i.e. treats 1 as unconfigured) -> red.
func TestMaxSandboxesOneIsTheTightestConfiguredLimit(t *testing.T) {
	m, err := NewMaxSandboxes(1)
	if err != nil {
		t.Fatalf("NewMaxSandboxes(1): %v", err)
	}
	if !m.Configured() {
		t.Fatal("Configured() = false for 1; a limit of one sandbox was asked for")
	}
	if !m.Admits(0) {
		t.Error("Admits(0) = false; the first sandbox must be admitted")
	}
	if m.Admits(1) {
		t.Error("Admits(1) = true; the second sandbox must be refused")
	}
}

// TestMaxSandboxesStringIsTheOperatorNumber: the report prints this, so it must be
// the number and nothing a reader has to parse. The unconfigured case is the
// literal word, never a 0 dressed up as a capacity.
func TestMaxSandboxesStringIsTheOperatorNumber(t *testing.T) {
	for n, want := range map[int]string{0: "unconfigured", 1: "1", 12: "12"} {
		m, err := NewMaxSandboxes(n)
		if err != nil {
			t.Fatalf("NewMaxSandboxes(%d): %v", n, err)
		}
		if got := m.String(); got != want {
			t.Errorf("MaxSandboxes(%d).String() = %q, want %q", n, got, want)
		}
	}
	// The zero VALUE is also unconfigured, so a Deps built without a capacity
	// behaves exactly like an explicit 0. This is what keeps the default inert.
	var zero MaxSandboxes
	if zero.Configured() || zero.String() != "unconfigured" {
		t.Errorf("zero MaxSandboxes: Configured()=%v String()=%q, want false/unconfigured",
			zero.Configured(), zero.String())
	}
	if !zero.Admits(1 << 20) {
		t.Error("zero MaxSandboxes refused a create; unwired must mean uncapped")
	}
}

// errAtCapacityText keeps the sentinel's wording from drifting into something a
// human cannot act on.
func TestErrInvalidCapacityNamesTheProblem(t *testing.T) {
	_, err := NewMaxSandboxes(-1)
	if err == nil {
		t.Fatal("NewMaxSandboxes(-1) returned nil error")
	}
	var want = fmt.Sprint(ErrInvalidCapacity)
	if !errors.Is(err, ErrInvalidCapacity) {
		t.Fatalf("error %v is not ErrInvalidCapacity", err)
	}
	if got := err.Error(); len(got) <= len(want) {
		t.Errorf("error %q carries the sentinel and no value; a reader needs the number", got)
	}
}
