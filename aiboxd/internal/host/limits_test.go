package host

import "testing"

// TestRequiredMultipliesByPerVM is the whole arithmetic of the fd prerequisite: one
// sandbox's descriptor budget times the number of sandboxes.
//
// MUTATION: drop the *perVM term (return capacity) -> red at every perVM != 1 case;
// this is the mutation the density model names, and it is why the table carries a
// non-unit perVM at all.
func TestRequiredMultipliesByPerVM(t *testing.T) {
	for _, tc := range []struct {
		capacity, perVM, want uint64
	}{
		{capacity: 0, perVM: 3, want: 0},
		{capacity: 1, perVM: 3, want: 3},
		{capacity: 8, perVM: 3, want: 24},
		{capacity: 1, perVM: 1, want: 1},
		{capacity: 100, perVM: 64, want: 6400},
	} {
		if got := Required(tc.capacity, tc.perVM); got != tc.want {
			t.Errorf("Required(%d, %d) = %d, want %d", tc.capacity, tc.perVM, got, tc.want)
		}
	}
}

// TestRequiredIsZeroWhenUnconfigured: with no limit there is nothing to size
// against, so the requirement is 0 and nothing may refuse on it. This is what keeps
// an uncapped daemon from failing startup on an unmeasured host.
//
// MUTATION: return perVM for capacity 0 -> red, and preflight would refuse an
// uncapped daemon.
func TestRequiredIsZeroWhenUnconfigured(t *testing.T) {
	for _, perVM := range []uint64{0, 1, 3, 1000} {
		if got := Required(0, perVM); got != 0 {
			t.Errorf("Required(0, %d) = %d, want 0: nothing is sized when no limit is set",
				perVM, got)
		}
	}
}

// TestBindingNamesWhichConstraintBindsFirst pins the ADVISORY computation: given the
// three values, which runs out first, and the capacity it would allow.
//
// It is advisory only — nothing refuses on it — so the test states the ordering
// rather than a verdict.
//
// MUTATION: compare RAM in MiB against fds without converting, or return the first
// constraint unconditionally -> red on the cases where a non-RAM constraint binds.
func TestBindingNamesWhichConstraintBindsFirst(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   BindingInput
		want Binding
	}{
		{
			name: "RAM binds",
			in:   BindingInput{MemoryMiBAvailable: 1024, MemoryMiBPerVM: 256, NoFileHard: 1000000, NoFilePerVM: 3, ARPEntries: 1000000},
			want: Binding{Constraint: ConstraintMemory, Capacity: 4},
		},
		{
			name: "fds bind",
			in:   BindingInput{MemoryMiBAvailable: 100000, MemoryMiBPerVM: 256, NoFileHard: 300, NoFilePerVM: 3, ARPEntries: 1000000},
			want: Binding{Constraint: ConstraintNoFile, Capacity: 100},
		},
		{
			name: "ARP binds",
			in:   BindingInput{MemoryMiBAvailable: 100000, MemoryMiBPerVM: 256, NoFileHard: 1000000, NoFilePerVM: 3, ARPEntries: 306},
			want: Binding{Constraint: ConstraintARP, Capacity: 102},
		},
		{
			name: "all zero per-VM is unknown",
			in:   BindingInput{},
			want: Binding{Constraint: ConstraintUnknown},
		},
		{
			name: "no memory fact is unknown",
			in:   BindingInput{MemoryMiBAvailable: 0, MemoryMiBPerVM: 256, NoFileHard: 900, NoFilePerVM: 3, ARPEntries: 900},
			want: Binding{Constraint: ConstraintUnknown},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Binds(tc.in)
			if got.Constraint != tc.want.Constraint {
				t.Errorf("Binds().Constraint = %v, want %v", got.Constraint, tc.want.Constraint)
			}
			if tc.want.Constraint != ConstraintUnknown && got.Capacity != tc.want.Capacity {
				t.Errorf("Binds().Capacity = %d, want %d", got.Capacity, tc.want.Capacity)
			}
		})
	}
}

// TestBindingIsTheMinimumNotTheFirst: a badly ordered comparison would report RAM
// whenever RAM is present, which is the failure mode a naive implementation has.
// This states it directly.
func TestBindingIsTheMinimumNotTheFirst(t *testing.T) {
	// RAM allows 10, fds allow 2, ARP allows 1000: fds must win.
	got := Binds(BindingInput{
		MemoryMiBAvailable: 2560, MemoryMiBPerVM: 256,
		NoFileHard: 6, NoFilePerVM: 3,
		ARPEntries: 3000,
	})
	if got.Constraint != ConstraintNoFile || got.Capacity != 2 {
		t.Fatalf("Binds = %+v, want {NoFile 2}: the binding constraint is the smallest capacity", got)
	}
}

// TestConstraintStringsAreStable: status prints these, so the wording is a contract.
func TestConstraintStringsAreStable(t *testing.T) {
	for c, want := range map[Constraint]string{
		ConstraintMemory:  "memory",
		ConstraintNoFile:  "file descriptors",
		ConstraintARP:     "neighbour table",
		ConstraintUnknown: "unknown",
	} {
		if got := c.String(); got != want {
			t.Errorf("Constraint(%d).String() = %q, want %q", int(c), got, want)
		}
	}
}
