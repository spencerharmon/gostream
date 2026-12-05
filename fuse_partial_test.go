package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/hanwen/go-fuse/v2/fuse"
	"gostream/internal/gostorm/torr"
	"gostream/internal/testtorrent"
	"gostream/internal/warmup"
)

func TestFUSEPartialNeverSignalsEOF(t *testing.T) {
	for _, multi := range []bool{false, true} {
		for _, cause := range []string{"no_progress", "progressing_slow", "cancelled", "deadline"} {
			t.Run(fmt.Sprintf("multi=%v/%s", multi, cause), func(t *testing.T) {
				f, h := fuseFixture(t, multi)
				demandPolicy = torr.ReadPolicy{Max: 180 * time.Millisecond, Idle: 500 * time.Millisecond, Poll: 5 * time.Millisecond}
				if cause == "no_progress" {
					demandPolicy.Max, demandPolicy.Idle = time.Second, 120*time.Millisecond
				}
				off := int64(3<<20) + 123
				piece := int((f.FileOffset + off) / testtorrent.PieceSize)
				partialLen := int(int64((piece+1)*testtorrent.PieceSize) - f.FileOffset - off)
				data := make([]byte, 2*testtorrent.PieceSize)
				ctx, cancel := context.WithCancel(context.Background())
				if cause == "deadline" {
					cancel()
					ctx, cancel = context.WithTimeout(context.Background(), 160*time.Millisecond)
				}
				defer cancel()
				type result struct {
					res fuse.ReadResult
					err syscall.Errno
				}
				done := make(chan result, 1)
				start := time.Now()
				go func() { r, e := h.Read(ctx, data, off); done <- result{r, e} }()
				waitFor(t, func() bool { return f.Engine.PieceState(piece).Priority != 0 })
				// A verified middle piece arrives AFTER demand has blocked. The next
				// piece stays missing, so the reader must retain the partial's cause.
				time.Sleep(25 * time.Millisecond)
				if err := f.Piece(piece); err != nil {
					t.Fatal(err)
				}
				waitFor(t, func() bool { return f.Engine.PieceState(piece+1).Priority != 0 })
				if cause == "cancelled" {
					cancel()
				}
				var r result
				select {
				case r = <-done:
				case <-time.After(time.Second):
					t.Fatal("partial demand did not terminate")
				}
				wantErrno := syscall.ETIMEDOUT
				if cause == "cancelled" {
					wantErrno = syscall.EINTR
				}
				if r.err != wantErrno || r.res != nil {
					t.Fatalf("non-EOF partial must return errno, not short success: result=%T errno=%v", r.res, r.err)
				}
				obs := torr.LastRead(f.Hash)
				if obs == nil || obs.Cause != cause || obs.Bytes != partialLen || obs.Offset != off || obs.Length != len(data) || obs.FileID != f.FileID || obs.ObservedAt.Before(start) || time.Since(start) > time.Second {
					t.Fatalf("partial observation %+v elapsed=%v", obs, time.Since(start))
				}
				if !bytes.Equal(data[:partialLen], f.Expected(off, partialLen)) || !bytes.Equal(raCache.Get(h.path, off, off+int64(partialLen)-1), data[:partialLen]) {
					t.Fatal("verified partial not retained exactly for retry")
				}
				if len(demandSlots) != 0 || f.Engine.PieceState(piece+1).Priority != 0 {
					t.Fatal("failed partial leaked slot/reader priority")
				}
				// Repeating the SAME requested range after the remaining pieces arrive
				// must return exact media bytes, not cached zero-fill/false EOF.
				if err := f.Fill(off, int64(len(data))); err != nil {
					t.Fatal(err)
				}
				r.res, r.err = h.Read(context.Background(), data, off)
				if r.err != 0 || r.res.Size() != len(data) || !bytes.Equal(data, f.Expected(off, len(data))) {
					t.Fatalf("retry result=%T errno=%v", r.res, r.err)
				}
				// A true media EOF is the only legitimate short-success response.
				eofOff := h.size - 17
				if err := f.Fill(eofOff, 17); err != nil {
					t.Fatal(err)
				}
				r.res, r.err = h.Read(context.Background(), data, eofOff)
				if r.err != 0 || r.res.Size() != 17 || !bytes.Equal(data[:17], f.Expected(eofOff, 17)) || torr.LastRead(f.Hash).Cause != "eof" {
					t.Fatalf("media EOF result=%T errno=%v", r.res, r.err)
				}
			})
		}
	}
}

func TestFUSEPrematureNativeEOFIsError(t *testing.T) {
	f, h := fuseFixture(t, false)
	h.size++ // FUSE's declared media size disagrees with native metadata.
	off := int64(testtorrent.FileSize - 10)
	if err := f.Fill(off, 10); err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 40)
	res, errno := h.Read(context.Background(), data, off)
	if errno != syscall.EIO || res != nil || !bytes.Equal(data[:10], f.Expected(off, 10)) {
		t.Fatalf("premature EOF: result=%T errno=%v", res, errno)
	}
	if obs := torr.LastRead(f.Hash); obs.Cause != "io_error" || obs.Bytes != 10 || obs.Offset != off || obs.Length != len(data) {
		t.Fatalf("premature EOF observation %+v", obs)
	}
}

func TestFUSEWarmupBoundaryIsNotMediaEOF(t *testing.T) {
	f, h := fuseFixture(t, false)
	dir := t.TempDir()
	prefix := 4096
	if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%s-%d.warmup", f.Hash, f.FileID)), f.Expected(0, prefix), 0600); err != nil {
		t.Fatal(err)
	}
	old := warmup.DiskWarmup
	warmup.DiskWarmup = warmup.NewDiskWarmupCache(dir)
	t.Cleanup(func() { warmup.DiskWarmup.RemoveHash(f.Hash); warmup.DiskWarmup = old })
	data := make([]byte, 8192)
	res, errno := h.Read(context.Background(), data, 0)
	if errno != syscall.ETIMEDOUT || res != nil {
		t.Fatalf("warmup boundary became false EOF: result=%T errno=%v", res, errno)
	}
	if obs := torr.LastRead(f.Hash); obs.Cause != "no_progress" || obs.Bytes != prefix || obs.Length != len(data) || obs.Offset != 0 {
		t.Fatalf("warmup partial %+v", obs)
	}
	if err := f.Fill(0, int64(len(data))); err != nil {
		t.Fatal(err)
	}
	res, errno = h.Read(context.Background(), data, 0)
	if errno != 0 || res.Size() != len(data) || !bytes.Equal(data, f.Expected(0, len(data))) {
		t.Fatalf("warmup retry result=%T errno=%v", res, errno)
	}
}
