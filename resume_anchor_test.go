package main

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"gostream/internal/metadb"
	"gostream/internal/testtorrent"
)

const mb = int64(1 << 20)

// Exercise the real seed site, blocked native pump, FUSE Read (including a cache
// hit), and persisted SQLite anchor. A helper-only seek test missed the migration.
func TestFUSEResumeAnchorFirstRead(t *testing.T) {
	for _, off := range []int64{0, 6*mb - 4096, 3 * mb, 9 * mb} {
		t.Run(fmt.Sprint(off), func(t *testing.T) {
			f, h := fuseFixtureSized(t, false, 80*mb)
			db, err := metadb.New(filepath.Join(t.TempDir(), "state.db"), nil)
			if err != nil {
				t.Fatal(err)
			}
			oldDB := stateDB
			stateDB = db
			t.Cleanup(func() { stateDB = oldDB; db.Close() })
			pbs := &PlaybackState{Path: h.path, Hash: f.Hash, LastSeekOff: 6 * mb, LastReadAt: time.Now()}
			playbackRegistry.Store(h.path, pbs)
			t.Cleanup(func() { playbackRegistry.Delete(h.path) })
			savePlaybackStateToDB(pbs)
			// Keep the demanded bytes cached: retargeting cannot rely on a cache miss.
			data := make([]byte, 4096)
			raCache.Put(h.path, off, off+int64(len(data))-1, f.Expected(off, len(data)))
			h.startNativePump(f.Hash, f.FileID)
			t.Cleanup(func() {
				h.pumpCancel()
				waitFor(t, func() bool { h.mu.Lock(); defer h.mu.Unlock(); return !h.hasSlot })
				globalOpenTracker.Dec(h.hash, h.path)
			})
			if !h.anchorSeeded.Load() {
				t.Fatal("pump was not seeded from the persisted anchor")
			}
			val, ok := activePumps.Load(h.path)
			if !ok {
				t.Fatal("seeded pump absent")
			}
			ps := val.(*NativePumpState)
			anchorPiece := int(atomic.LoadInt64(&h.lastOff) / testtorrent.PieceSize)
			waitFor(t, func() bool { return f.Engine.PieceState(anchorPiece).Priority != 0 })
			res, errno := h.Read(context.Background(), data, off)
			if errno != 0 || res.Size() != len(data) || !bytes.Equal(data, f.Expected(off, len(data))) {
				t.Fatalf("first read: result=%T errno=%v", res, errno)
			}
			if h.anchorSeeded.Load() {
				t.Fatal("first valid read did not consume the seed")
			}
			ps.demandMu.Lock()
			seq, target := ps.demandSeq, ps.demandOff
			ps.demandMu.Unlock()
			if anchorSeedMismatch(6*mb, off, gc().ReadAheadBudget) {
				if seq != 1 || target != off || atomic.LoadInt64(&ps.playerOff) != off {
					t.Fatalf("cached first-read mismatch did not retarget: seq=%d target=%d", seq, target)
				}
				waitFor(t, func() bool { return f.Engine.PieceState(anchorPiece).Priority == 0 })
			} else if seq != 0 {
				t.Fatal("near-anchor cached first read unnecessarily interrupted pump")
			}
			pbs.mu.RLock()
			position := pbs.LastSeekOff
			pbs.mu.RUnlock()
			if position != off {
				t.Fatalf("anchor must track latest non-probe demand (including backward seek): %d != %d", position, off)
			}
			if off == 0 {
				records, err := db.LoadPlaybackStates(time.Hour)
				if err != nil || len(records) != 1 || records[0].LastSeekOff != 0 {
					t.Fatalf("head start did not clear SQLite anchor: %+v %v", records, err)
				}
			}
		})
	}
}

func TestAnchorSeedMismatchBoundaries(t *testing.T) {
	for _, tc := range []struct {
		seed, off int64
		want      bool
	}{{6445 * mb, 0, true}, {6445 * mb, 6345 * mb, false}, {1000 * mb, 9000 * mb, true}, {0, 0, false}, {-1, 0, false}} {
		if got := anchorSeedMismatch(tc.seed, tc.off, 256*mb); got != tc.want {
			t.Fatalf("seed=%d off=%d: %v", tc.seed, tc.off, got)
		}
	}
}
