package torrstor

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/anacrolix/torrent/metainfo"
)

func testInfo(pieceLen int64, total int64) *metainfo.Info {
	n := (total + pieceLen - 1) / pieceLen
	return &metainfo.Info{Name: "t.mkv", PieceLength: pieceLen, Length: total, Pieces: make([]byte, 20*n)}
}

func setupStore(t *testing.T, gb string) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("GOSTREAM_PIECE_STORE_DIR", dir)
	t.Setenv("GOSTREAM_PIECE_STORE_GB", gb)
	resetPieceStoreForTest()
	t.Cleanup(resetPieceStoreForTest)
	return dir
}

func waitHas(t *testing.T, d *diskTorrent, i int) {
	t.Helper()
	for j := 0; j < 200 && !d.has(i); j++ {
		time.Sleep(5 * time.Millisecond)
	}
	if !d.has(i) {
		t.Fatalf("piece %d not persisted", i)
	}
}

func TestPieceStore_PersistsAcrossReopen_AndServesReads(t *testing.T) {
	setupStore(t, "1")
	info := testInfo(16, 40) // pieces: 16, 16, 8 (short last piece)
	var h metainfo.Hash
	h[0] = 1

	d := openDiskTorrent(h, info)
	if d == nil {
		t.Fatal("store disabled")
	}
	p0 := bytes.Repeat([]byte{'a'}, 16)
	p2 := append(bytes.Repeat([]byte{'c'}, 8), make([]byte, 8)...) // RAM buffers are full piece length
	d.queueStore(0, p0)
	d.queueStore(2, p2)
	waitHas(t, d, 0)
	waitHas(t, d, 2)
	if d.has(1) {
		t.Fatal("piece 1 never stored")
	}
	d.close()

	// "Restart": a new open restores completion and serves the bytes.
	d2 := openDiskTorrent(h, info)
	defer d2.close()
	if !d2.has(0) || d2.has(1) || !d2.has(2) {
		t.Fatalf("restored completion wrong: %v", d2.complete)
	}
	buf := make([]byte, 16)
	n, err := d2.readAt(2, buf, 0)
	if err != nil || n != 8 || !bytes.Equal(buf[:8], bytes.Repeat([]byte{'c'}, 8)) {
		t.Fatalf("short last piece read: n=%d err=%v %q", n, err, buf[:n])
	}
	n, _ = d2.readAt(0, buf[:4], 12)
	if n != 4 || string(buf[:4]) != "aaaa" {
		t.Fatalf("offset read: %q", buf[:n])
	}

	// Hash failure forgets the piece, durably.
	d2.forget(0)
	d2.close()
	d3 := openDiskTorrent(h, info)
	defer d3.close()
	if d3.has(0) || !d3.has(2) {
		t.Fatalf("forget not durable: %v", d3.complete)
	}
}

func TestPieceStore_QuotaEvictsLeastRecentlyUsedUnloadedTorrents(t *testing.T) {
	dir := setupStore(t, "1")
	pieceStoreInit()
	pieceStoreQuota = 3 * 4096 // tiny quota for the test (allocation is block-granular)

	mk := func(b byte, age time.Duration) string {
		var h metainfo.Hash
		h[0] = b
		hex := h.HexString()
		_ = os.WriteFile(filepath.Join(dir, hex+piecesSuffix), bytes.Repeat([]byte{b}, 4096), 0o644)
		_ = os.WriteFile(filepath.Join(dir, hex+doneSuffix), []byte{1}, 0o644)
		at := time.Now().Add(-age)
		_ = os.Chtimes(filepath.Join(dir, hex+doneSuffix), at, at)
		return hex
	}
	oldest := mk(10, 3*time.Hour)
	middle := mk(11, 2*time.Hour)
	newest := mk(12, time.Hour)

	// A loaded torrent is never evicted, however old.
	var lh metainfo.Hash
	lh[0] = 13
	loaded := openDiskTorrent(lh, testInfo(4096, 4096))
	defer loaded.close()
	loaded.queueStore(0, bytes.Repeat([]byte{9}, 4096))
	waitHas(t, loaded, 0)
	_ = os.Chtimes(filepath.Join(dir, lh.HexString()+doneSuffix), time.Now().Add(-10*time.Hour), time.Now().Add(-10*time.Hour))

	enforcePieceStoreQuota()

	exists := func(hex string) bool { _, err := os.Stat(filepath.Join(dir, hex+piecesSuffix)); return err == nil }
	if exists(oldest) || exists(middle) {
		t.Fatal("LRU torrents should be evicted first")
	}
	if !exists(newest) || !exists(lh.HexString()) {
		t.Fatal("newest and loaded torrents must survive")
	}
}

func TestPieceStore_Disabled(t *testing.T) {
	setupStore(t, "0")
	var h metainfo.Hash
	if d := openDiskTorrent(h, testInfo(16, 32)); d != nil {
		t.Fatal("store should be disabled at 0 GB")
	}
	var nilStore *diskTorrent
	if nilStore.has(0) {
		t.Fatal("nil store has nothing")
	}
}
