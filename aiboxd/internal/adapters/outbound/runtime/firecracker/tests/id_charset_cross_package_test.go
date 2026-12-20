package tests

import (
	firecracker "aiboxd/internal/adapters/outbound/runtime/firecracker"
	"aiboxd/internal/domain/sandbox/model"
	"aiboxd/internal/domain/sandbox/ports"
	"context"
	"errors"
	"strings"
	"testing"

	"aiboxd/internal/shared/image"
)

// mustAttachment constructs the spec's attachment, failing loudly rather than
// silently handing Boot a zero value: every field here is deliberately valid, so
// a construction error would mean this test's fixture drifted from the value
// object's rules.
func mustAttachment(spec model.AttachmentSpec) model.Attachment {
	att, err := model.NewAttachment(spec)
	if err != nil {
		panic("mustAttachment: " + err.Error())
	}
	return att
}

// TestEveryAcceptedNameIsAcceptedByTheRuntime is the test that would have caught
// the '_' defect before a live run did.
//
// The defect was not that either rule was wrong on its own; it was that TWO
// rules disagreed. The domain accepted [A-Za-z0-9._-], the adapter re-validated
// "[A-Za-z0-9._-]" from its own copy, the real jailer accepted [A-Za-z0-9.-],
// and nothing compared the domain's answer with the runtime's. A name could
// therefore be created and never booted.
//
// So this test asserts the IMPLICATION, over a table that spans the charset:
//
//	domain accepts id  =>  the firecracker adapter accepts id
//
// The reverse is deliberately not asserted: the domain accepts some ids the
// adapter refuses for reasons that are NOT the alphabet. "." and ".." pass the
// charset and are refused as unusable path components. That asymmetry is safe —
// nothing is created and then fails to boot — so the table below spans only ids
// the domain might accept, and the implication checked is the one-way one from
// the header.
//
// The adapter is asked through its public entry point, Runtime.Boot, on a
// runtime whose configured paths do not exist. A refused id returns at the
// first validation step (errors.Is ErrInvalidSpec, message naming the sandbox
// id); an accepted one proceeds past validation and fails later on a missing
// file. The two are distinguished by exactly that, so the check keeps holding
// if the rule is expressed differently later.
func TestEveryAcceptedNameIsAcceptedByTheRuntime(t *testing.T) {
	// Every byte the two alphabets have ever claimed, plus the character that
	// produced the observed jailer error and its neighbours.
	ids := []string{
		"a", "Z", "0",
		"-",
		"alpine-3.20",
		"alpine_3.20", // the reported failure
		"my.sandbox.v2",
		"a.b_c-d",
		"_leading",
		"trailing_",
		"ABCdef0123.-_",
		"sandbox-" + strings.Repeat("a", 60) + ".1",
	}

	mem, err := model.NewMemoryMiB(256)
	if err != nil {
		t.Fatal(err)
	}
	img, err := image.ParseImageRef("alpine:3.20")
	if err != nil {
		t.Fatal(err)
	}

	// The table must still span both outcomes, or it proves nothing: every id
	// accepted would hide a drift and every id refused would never boot.
	var accepted, refused int
	for _, id := range ids {
		if _, err := model.NewSandbox(id, img, mem, 1); err != nil {
			refused++
		} else {
			accepted++
		}
	}
	if accepted == 0 || refused == 0 {
		t.Fatalf("the table has %d accepted and %d refused ids; it must contain both", accepted, refused)
	}

	rt, err := firecracker.New(firecracker.Config{
		JailerPath: "/nonexistent/jailer-v1.17.0-x86_64",
		ExecPath:   "/nonexistent/firecracker-v1.17.0-x86_64",
		ChrootBase: "/nonexistent/jail",
		RunUID:     1000,
		RunGID:     1000,
		NetNSDir:   "/nonexistent/netns",
	})
	if err != nil {
		t.Fatalf("firecracker.New: %v", err)
	}

	for _, id := range ids {
		t.Run(id, func(t *testing.T) {
			_, domainErr := model.NewSandbox(id, img, mem, 1)
			domainAccepts := domainErr == nil

			_, bootErr := rt.Boot(context.Background(), ports.BootSpec{
				SandboxID:  id,
				VCPUs:      1,
				MemoryMiB:  model.MinMemoryMiB,
				KernelPath: "/nonexistent/vmlinux",
				RootFSPath: "/nonexistent/rootfs.erofs",
				Network: mustAttachment(model.AttachmentSpec{
					TAP:       "tap-x",
					IP:        "10.0.0.2",
					MAC:       "02:00:00:00:00:02",
					NetworkID: "netns-x",
				}),
			})
			runtimeRejectsID := errors.Is(bootErr, firecracker.ErrInvalidSpec) &&
				strings.Contains(bootErr.Error(), "sandbox id")

			if domainAccepts && runtimeRejectsID {
				t.Fatalf("domain accepts %q but the firecracker adapter refuses it (%v): "+
					"the two rules have drifted apart, so a create succeeds and the boot fails", id, bootErr)
			}
			if !domainAccepts && !runtimeRejectsID {
				t.Fatalf("domain refuses %q (%v) but the adapter accepts it: a name the API "+
					"rejects would be one the runtime could have booted", id, domainErr)
			}
		})
	}
}

// TestTheAdapterRefusesWhatTheJailerRefuses names the rule as the READER sees it,
// so this package cannot pass merely by copying a widened domain validator: the
// jailer's observed message is "Invalid char (_) at position 6".
func TestTheAdapterRefusesWhatTheJailerRefuses(t *testing.T) {
	rt, err := firecracker.New(firecracker.Config{
		JailerPath: "/nonexistent/jailer-v1.17.0-x86_64",
		ExecPath:   "/nonexistent/firecracker-v1.17.0-x86_64",
		ChrootBase: "/nonexistent/jail",
		RunUID:     1000,
		RunGID:     1000,
		NetNSDir:   "/nonexistent/netns",
	})
	if err != nil {
		t.Fatalf("firecracker.New: %v", err)
	}

	// A complete spec except for the id: the id must be the FIRST thing refused,
	// so the assertion cannot pass because some later field was empty.
	_, err = rt.Boot(context.Background(), ports.BootSpec{
		SandboxID:  "alpine_3.20",
		VCPUs:      1,
		MemoryMiB:  model.MinMemoryMiB,
		KernelPath: "/nonexistent/vmlinux",
		RootFSPath: "/nonexistent/rootfs.erofs",
		Network: mustAttachment(model.AttachmentSpec{
			TAP:       "tap-x",
			IP:        "10.0.0.2",
			MAC:       "02:00:00:00:00:02",
			NetworkID: "netns-x",
		}),
	})
	if !errors.Is(err, firecracker.ErrInvalidSpec) {
		t.Fatalf("Boot(alpine_3.20) err = %v, want errors.Is(_, ErrInvalidSpec): "+
			"the jailer refuses '_' and this adapter hands the id to it verbatim", err)
	}
	if !strings.Contains(err.Error(), "sandbox id") || !strings.Contains(err.Error(), "_") {
		t.Errorf("err = %v, want it to name the sandbox id and the offending character", err)
	}
}
