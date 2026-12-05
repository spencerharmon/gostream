package native_test

import (
	"bytes"
	"context"
	"fmt"
	"runtime"
	"testing"
	"time"

	"gostream/internal/gostorm/native"
	"gostream/internal/gostorm/torr"
	"gostream/internal/testtorrent"
)

var fixturePolicy = torr.ReadPolicy{Max: 800 * time.Millisecond, Idle: 180 * time.Millisecond, Poll: 5 * time.Millisecond}

func TestDemandedRangeVerifiedProgress(t *testing.T) {
	for _, multi := range []bool{false, true} {
		t.Run(fmt.Sprintf("multi=%v", multi), func(t *testing.T) {
			f := testtorrent.New(t, multi)
			if err := f.Fill(0, 1<<20); err != nil {
				t.Fatal(err)
			}
			c := native.NewNativeClientWithLookup(f.Lookup, fixturePolicy)
			head := make([]byte, 1<<20)
			if n, err := c.FetchBlock(f.Hash, f.FileID, 0, head); err != nil || n != len(head) || !bytes.Equal(head, f.Expected(0, len(head))) {
				t.Fatalf("head: %d %v", n, err)
			}
			off := int64(3<<20) + 123
			data := make([]byte, 3*testtorrent.PieceSize)
			startPiece := int((f.FileOffset + off) / testtorrent.PieceSize)
			released := make(chan error, 1)
			go func() {
				for i := startPiece; i <= int((f.FileOffset+off+int64(len(data))-1)/testtorrent.PieceSize); i++ {
					time.Sleep(100 * time.Millisecond)
					if err := f.Piece(i); err != nil {
						released <- err
						return
					}
				}
				released <- nil
			}()
			started := time.Now()
			n, err := c.FetchBlock(f.Hash, f.FileID, off, data)
			elapsed := time.Since(started)
			if releaseErr := <-released; releaseErr != nil {
				t.Fatal(releaseErr)
			}
			if err != nil || n != len(data) || !bytes.Equal(data, f.Expected(off, len(data))) {
				t.Fatalf("middle n=%d cause=%s err=%v", n, torr.ReadCause(err), err)
			}
			if elapsed < 350*time.Millisecond || elapsed > time.Second {
				t.Fatalf("progress budget elapsed %v", elapsed)
			}
			// A different middle has no pieces. Cached head must not count as progress.
			started = time.Now()
			n, err = c.FetchBlock(f.Hash, f.FileID, 6<<20, data)
			if n != 0 || torr.ReadCause(err) != "no_progress" || time.Since(started) > 500*time.Millisecond {
				t.Fatalf("stalled %d %v (%v)", n, err, time.Since(started))
			}
		})
	}
}

func TestSlowBudgetEOFAndFailures(t *testing.T) {
	f := testtorrent.New(t, true)
	policy := torr.ReadPolicy{Max: 230 * time.Millisecond, Idle: 180 * time.Millisecond, Poll: 5 * time.Millisecond}
	c := native.NewNativeClientWithLookup(f.Lookup, policy)
	off := int64(3 << 20)
	data := make([]byte, 4*testtorrent.PieceSize)
	release := make(chan error, 1)
	go func() {
		time.Sleep(90 * time.Millisecond)
		err := f.Fill(off, testtorrent.PieceSize)
		if err == nil {
			time.Sleep(90 * time.Millisecond)
			err = f.Fill(off+testtorrent.PieceSize, testtorrent.PieceSize)
		}
		release <- err
	}()
	n, err := c.FetchBlock(f.Hash, f.FileID, off, data)
	if e := <-release; e != nil {
		t.Fatal(e)
	}
	if n == 0 || n == len(data) || torr.ReadCause(err) != "progressing_slow" || !bytes.Equal(data[:n], f.Expected(off, n)) {
		t.Fatalf("partial slow n=%d err=%v", n, err)
	}
	if err := f.Fill(testtorrent.FileSize-20, 20); err != nil {
		t.Fatal(err)
	}
	n, err = c.FetchBlock(f.Hash, f.FileID, testtorrent.FileSize-20, data[:40])
	if n != 20 || torr.ReadCause(err) != "eof" || !bytes.Equal(data[:n], f.Expected(testtorrent.FileSize-20, n)) {
		t.Fatalf("legitimate EOF %d %v", n, err)
	}
	for _, tc := range []struct {
		hash  string
		id    int
		off   int64
		cause string
	}{
		{f.Hash, f.FileID, -1, "invalid_range"}, {f.Hash, f.FileID, testtorrent.FileSize + 1, "invalid_range"}, {f.Hash, 999, 0, "file_missing"}, {"missing", 1, 0, "not_loaded"},
	} {
		n, err := c.FetchBlock(tc.hash, tc.id, tc.off, data)
		if n != 0 || torr.ReadCause(err) != tc.cause {
			t.Fatalf("%+v: %d %v", tc, n, err)
		}
	}
	before := runtime.NumGoroutine()
	for i := 0; i < 20; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
		n, err = c.FetchBlockContext(ctx, f.Hash, f.FileID, 7<<20, data)
		cancel()
		if n != 0 || torr.ReadCause(err) != "deadline" {
			t.Fatalf("deadline %d %v", n, err)
		}
	}
	if after := runtime.NumGoroutine(); after > before+3 {
		t.Fatalf("goroutines leaked: %d -> %d", before, after)
	}
	// All demand readers must have removed their priorities after cancellation.
	if priority := f.Engine.PieceState(int((f.FileOffset + (7 << 20)) / testtorrent.PieceSize)).Priority; priority != 0 {
		t.Fatalf("reader priority leaked: %v", priority)
	}
}

func TestReaderInterruptCloseAndGateCancellation(t *testing.T) {
	f := testtorrent.New(t, false)
	c := native.NewNativeClientWithLookup(f.Lookup, fixturePolicy)
	r := c.NewStreamReader(f.Hash, 1, testtorrent.FileSize)
	done := make(chan error, 1)
	go func() { _, err := r.ReadAt(make([]byte, 4096), 3<<20); done <- err }()
	deadline := time.Now().Add(time.Second)
	for f.Engine.PieceState((3<<20)/testtorrent.PieceSize).Priority == 0 {
		if time.Now().After(deadline) {
			t.Fatal("reader did not request middle")
		}
		time.Sleep(time.Millisecond)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.ReadAtContext(ctx, make([]byte, 10), 5<<20); torr.ReadCause(err) != "cancelled" {
		t.Fatalf("gate %v", err)
	}
	r.Interrupt()
	select {
	case err := <-done:
		if torr.ReadCause(err) != "cancelled" {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("interrupt did not reach reader")
	}
	if err := f.Fill(5<<20, 4096); err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 4096)
	if n, err := r.ReadAt(data, 5<<20); err != nil || n != len(data) || !bytes.Equal(data, f.Expected(5<<20, len(data))) {
		t.Fatalf("seek after interrupt %d %v", n, err)
	}
	go func() { _, err := r.ReadAt(data, 6<<20); done <- err }()
	time.Sleep(10 * time.Millisecond)
	r.Close()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("close leaked reader")
	}
}
