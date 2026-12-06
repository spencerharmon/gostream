package main

import "testing"

const mb = int64(1 << 20)

// The 2026-12-05 Yojimbo EIO: the pump was seeded from a persisted 6445MB anchor (planted by a
// probe read) and the player started at 0. shouldInterruptForSeek ignores off == 0, so nothing
// re-anchored the pump; anchorSeedMismatch must catch exactly that first read.
func TestAnchorSeedMismatch_PlayerStartsAtHeadAwayFromAnchor(t *testing.T) {
	budget := 256 * mb
	if shouldInterruptForSeek(6445*mb, 0, budget) {
		t.Fatal("precondition: the regular seek detector ignores a first read at offset 0")
	}
	if !anchorSeedMismatch(6445*mb, 0, budget) {
		t.Fatal("a head start 6.4GB away from the seeded anchor must re-anchor the pump")
	}
}

func TestAnchorSeedMismatch_GenuineResumeNearAnchorKeepsIt(t *testing.T) {
	budget := 256 * mb
	for _, off := range []int64{6445 * mb, 6445*mb - 100*mb, 6445*mb + 100*mb} {
		if anchorSeedMismatch(6445*mb, off, budget) {
			t.Fatalf("a first read at %dMB is within budget of the anchor and must keep it", off/mb)
		}
	}
}

func TestAnchorSeedMismatch_FarForwardAndUnseeded(t *testing.T) {
	budget := 256 * mb
	if !anchorSeedMismatch(1000*mb, 9000*mb, budget) {
		t.Fatal("a first read far past the anchor must re-anchor the pump")
	}
	if anchorSeedMismatch(0, 0, budget) || anchorSeedMismatch(-1, 0, budget) {
		t.Fatal("an unseeded handle is never an anchor mismatch")
	}
}
