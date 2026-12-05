package native_test

import (
	"context"
	"io"
	"testing"
	"time"

	"gostream/internal/gostorm/native"
	"gostream/internal/testtorrent"
)

func TestDemandPriorityOverHeadTailPrefetch(t *testing.T) {
	f := testtorrent.New(t, true)
	c := native.NewNativeClientWithLookup(f.Lookup, fixturePolicy)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	backgroundDone := make(chan struct{}, 2)
	for _, off := range []int64{0, 7 << 20} {
		r := f.Engine.Files()[1].NewReader()
		r.SetBackground()
		r.SetReadahead(0)
		if _, err := r.Seek(off, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		go func() {
			defer func() { r.Close(); backgroundDone <- struct{}{} }()
			r.ReadContext(ctx, make([]byte, 4096))
		}()
	}
	done := make(chan error, 1)
	off := int64(3<<20) + 123
	go func() { _, err := c.FetchBlockContext(ctx, f.Hash, f.FileID, off, make([]byte, 4096)); done <- err }()
	end := time.Now().Add(time.Second)
	for {
		head := f.Engine.PieceState(int(f.FileOffset / testtorrent.PieceSize)).Priority
		tail := f.Engine.PieceState(int((f.FileOffset + (7 << 20)) / testtorrent.PieceSize)).Priority
		demand := f.Engine.PieceState(int((f.FileOffset + off) / testtorrent.PieceSize)).Priority
		if head > 0 && tail > 0 && demand > head && demand > tail {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("demand=%v head=%v tail=%v", demand, head, tail)
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
	<-backgroundDone
	<-backgroundDone
}
