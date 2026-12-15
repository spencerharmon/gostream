package torrstor

import (
	"bytes"
	"testing"

	"github.com/anacrolix/torrent/metainfo"
)

func TestReleaseIdlePersisted_FreesRAMOnlyForPersistedPiecesOfIdleTorrents(t *testing.T) {
	setupStore(t, "1")
	info := testInfo(16, 32) // two 16-byte pieces
	var h metainfo.Hash
	h[0] = 42
	c := NewCache(1<<20, NewStorage(1<<20))
	defer c.Close()
	c.Init(info, h)
	if c.disk == nil {
		t.Fatal("store disabled")
	}

	p0, p1 := c.pieces[0], c.pieces[1]
	data := bytes.Repeat([]byte{'x'}, 16)
	_, _ = p0.WriteAt(data, 0)
	_ = p0.MarkComplete() // persisted (queued)
	waitHas(t, c.disk, 0)
	_, _ = p1.WriteAt(bytes.Repeat([]byte{'y'}, 16), 0) // in RAM, not complete -> not on disk

	inRAM := func(p *Piece) bool { p.mPiece.mu.RLock(); defer p.mPiece.mu.RUnlock(); return p.mPiece.buffer != nil }

	// An active reader keeps everything hot.
	c.activeReaders.Add(1)
	c.releaseIdlePersisted()
	if !inRAM(p0) || !inRAM(p1) {
		t.Fatal("released RAM while a reader was active")
	}
	c.activeReaders.Add(-1)

	c.releaseIdlePersisted()
	if inRAM(p0) {
		t.Fatal("persisted piece of an idle torrent should leave RAM")
	}
	if !inRAM(p1) {
		t.Fatal("a piece that is not on disk must stay in RAM")
	}
	if !p0.Completion().Complete {
		t.Fatal("released piece must stay complete (served from disk)")
	}
	buf := make([]byte, 16)
	if n, err := p0.ReadAt(buf, 0); err != nil || n != 16 || !bytes.Equal(buf, data) {
		t.Fatalf("disk read after release: n=%d err=%v %q", n, err, buf)
	}
}
