package main

import (
	"bytes"
	"context"
	"fmt"
	"syscall"
	"testing"
	"time"

	"gostream/internal/gostorm/torr"
	"gostream/internal/testtorrent"
)

func TestFUSEVerifiedProgressAndDedup(t *testing.T) {
	for _, multi := range []bool{false, true} {
		t.Run(fmt.Sprint(multi), func(t *testing.T) {
			f, h := fuseFixture(t, multi)
			if err := f.Fill(0, 1<<20); err != nil {
				t.Fatal(err)
			}
			head := make([]byte, 1<<20)
			if res, e := h.Read(context.Background(), head, 0); e != 0 || res.Size() != len(head) || !bytes.Equal(head, f.Expected(0, len(head))) {
				t.Fatalf("head %v", e)
			}
			off := int64(3<<20) + 123
			data := make([]byte, 3*testtorrent.PieceSize)
			other := make([]byte, len(data))
			done := make(chan syscall.Errno, 2)
			go func() { _, e := h.Read(context.Background(), data, off); done <- e }()
			waitFor(t, func() bool { return f.Engine.PieceState(int((f.FileOffset+off)/testtorrent.PieceSize)).Priority != 0 })
			before := fetchFlightDedupCount.Load()
			go func() { _, e := h.Read(context.Background(), other, off); done <- e }()
			start := time.Now()
			for i := int((f.FileOffset + off) / testtorrent.PieceSize); i <= int((f.FileOffset+off+int64(len(data))-1)/testtorrent.PieceSize); i++ {
				time.Sleep(100 * time.Millisecond)
				if err := f.Piece(i); err != nil {
					t.Fatal(err)
				}
			}
			for i := 0; i < 2; i++ {
				select {
				case e := <-done:
					if e != 0 {
						t.Fatal(e)
					}
				case <-time.After(time.Second):
					t.Fatal("FUSE progress did not finish")
				}
			}
			if time.Since(start) < demandPolicy.Idle || fetchFlightDedupCount.Load() != before+1 || !bytes.Equal(data, f.Expected(off, len(data))) || !bytes.Equal(data, other) {
				t.Fatal("wrong bytes, blanket idle timeout, or dedup not exercised")
			}
			// Force a partial verified range then silence. Page-cache FUSE must return
			// errno, never a short success (which the kernel treats as EOF/zero-fill).
			partialOff := int64(6 << 20)
			if err := f.Fill(partialOff, 1); err != nil {
				t.Fatal(err)
			}
			partial := make([]byte, 2*testtorrent.PieceSize)
			res, e := h.Read(context.Background(), partial, partialOff)
			if e != syscall.ETIMEDOUT || res != nil {
				t.Fatalf("non-EOF partial must return errno, not data: %v %v", res, e)
			}
			obs := torr.LastRead(f.Hash)
			if obs.Bytes <= 0 || obs.Bytes >= len(partial) || !bytes.Equal(partial[:obs.Bytes], f.Expected(partialOff, obs.Bytes)) {
				t.Fatalf("wrong partial bytes: %+v", obs)
			}
			if obs.Cause != "no_progress" || obs.Offset != partialOff || obs.Length != len(partial) {
				t.Fatalf("partial cause/range lost %+v", obs)
			}
		})
	}
}
