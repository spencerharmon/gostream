package torrstor

import (
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/anacrolix/torrent/metainfo"

	"gostream/internal/gostorm/log"
	"gostream/internal/gostorm/settings"
)

// Persistent piece store: hash-verified pieces survive restarts.
//
// The RAM cache (MemPiece) stays the primary, hot store. In addition, when the
// engine marks a piece complete (it has passed the SHA-1 check), its bytes are
// written to a sparse per-torrent file <dir>/<hash>.pieces at offset
// index*pieceLength and a 1 at byte <index> of <dir>/<hash>.done. A piece whose
// RAM buffer was evicted, or every piece after a restart, is then still complete
// and is read from disk — no peers needed. Size is bounded by a quota; whole
// torrents are evicted least-recently-used first (by the .done file's mtime,
// touched on open and on reads), never one currently loaded.
//
// Configuration (environment):
//
//	GOSTREAM_PIECE_STORE_GB   quota in GB (default 60; 0 disables the store)
//	GOSTREAM_PIECE_STORE_DIR  directory (default <TorrentsSavePath>/pieces)
const (
	piecesSuffix = ".pieces"
	doneSuffix   = ".done"
)

var (
	pieceStoreOnce  sync.Once
	pieceStoreDir   string
	pieceStoreQuota int64
	pieceStoreOpen  sync.Map // hash hex -> *diskTorrent (loaded torrents; never evicted)
	pieceStoreBytes atomic.Int64
	pieceStoreQueue chan pieceWrite
	// Pieces whose disk write was skipped because the writer queue was full (metrics/logs).
	pieceStoreDropped atomic.Int64
)

type pieceWrite struct {
	d     *diskTorrent
	index int
	buf   []byte
}

// queueStore copies a verified piece and hands it to the background writer, never blocking
// the engine (MarkComplete can run under the client lock). A full queue drops the write: the
// piece stays RAM-only, exactly as before the store existed.
func (d *diskTorrent) queueStore(index int, buf []byte) {
	if d == nil || pieceStoreQueue == nil || index < 0 || index >= len(d.complete) || d.has(index) {
		return
	}
	size := d.pieceSize(index)
	if int64(len(buf)) < size {
		return
	}
	cp := make([]byte, size)
	copy(cp, buf[:size])
	select {
	case pieceStoreQueue <- pieceWrite{d, index, cp}:
	default:
		pieceStoreDropped.Add(1)
	}
}

// resetPieceStoreForTest re-arms initialisation (tests only).
func resetPieceStoreForTest() {
	pieceStoreOnce = sync.Once{}
	pieceStoreDir = ""
	pieceStoreQuota = 0
	pieceStoreBytes.Store(0)
}

func pieceStoreInit() {
	pieceStoreOnce.Do(func() {
		gb := int64(60)
		if v := strings.TrimSpace(os.Getenv("GOSTREAM_PIECE_STORE_GB")); v != "" {
			if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 0 {
				gb = n
			}
		}
		dir := strings.TrimSpace(os.Getenv("GOSTREAM_PIECE_STORE_DIR"))
		if dir == "" && settings.BTsets != nil && settings.BTsets.TorrentsSavePath != "" {
			dir = filepath.Join(settings.BTsets.TorrentsSavePath, "pieces")
		}
		if gb == 0 || dir == "" {
			log.TLogln("[PieceStore] disabled")
			return
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			log.TLogln("[PieceStore] disabled: cannot create", dir, err)
			return
		}
		pieceStoreDir = dir
		pieceStoreQuota = gb << 30
		pieceStoreBytes.Store(storeUsage())
		pieceStoreQueue = make(chan pieceWrite, 32)
		safeGo(func() {
			for w := range pieceStoreQueue {
				w.d.store(w.index, w.buf)
			}
		})
		log.TLogln("[PieceStore] enabled at", dir, "quota", gb, "GB, in use", pieceStoreBytes.Load()>>20, "MB")
		safeGo(func() {
			for {
				time.Sleep(5 * time.Minute)
				enforcePieceStoreQuota()
			}
		})
	})
}

// diskTorrent is one loaded torrent's on-disk piece file and completion map.
type diskTorrent struct {
	hash        string
	pieceLength int64
	totalLength int64
	data        *os.File
	done        *os.File
	mu          sync.RWMutex
	complete    []byte // 1 = verified on disk
	lastTouch   atomic.Int64
	closed      atomic.Bool
}

func openDiskTorrent(hash metainfo.Hash, info *metainfo.Info) *diskTorrent {
	pieceStoreInit()
	if pieceStoreDir == "" || info == nil || info.PieceLength <= 0 {
		return nil
	}
	hex := hash.HexString()
	base := filepath.Join(pieceStoreDir, hex)
	data, err := os.OpenFile(base+piecesSuffix, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		log.TLogln("[PieceStore] open", hex, err)
		return nil
	}
	done, err := os.OpenFile(base+doneSuffix, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		data.Close()
		log.TLogln("[PieceStore] open", hex, err)
		return nil
	}
	n := info.NumPieces()
	complete := make([]byte, n)
	read, _ := done.ReadAt(complete, 0)
	for i := read; i < n; i++ {
		complete[i] = 0
	}
	// A completion map from a different layout (should not happen for one infohash) is discarded.
	if fi, err := done.Stat(); err == nil && fi.Size() > int64(n) {
		complete = make([]byte, n)
		_ = done.Truncate(0)
	}
	d := &diskTorrent{hash: hex, pieceLength: info.PieceLength, totalLength: info.TotalLength(), data: data, done: done, complete: complete}
	d.touch()
	have := 0
	for _, b := range complete {
		if b == 1 {
			have++
		}
	}
	if have > 0 {
		log.TLogln("[PieceStore] restored", have, "of", n, "pieces for", hex)
	}
	pieceStoreOpen.Store(hex, d)
	return d
}

func (d *diskTorrent) pieceSize(index int) int64 {
	start := int64(index) * d.pieceLength
	size := d.totalLength - start
	if size > d.pieceLength {
		size = d.pieceLength
	}
	if size < 0 {
		size = 0
	}
	return size
}

func (d *diskTorrent) has(index int) bool {
	if d == nil {
		return false
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	return index >= 0 && index < len(d.complete) && d.complete[index] == 1
}

// store writes a verified piece and marks it complete. buf must hold the whole piece.
func (d *diskTorrent) store(index int, buf []byte) {
	if d == nil || index < 0 || index >= len(d.complete) {
		return
	}
	size := d.pieceSize(index)
	if int64(len(buf)) < size {
		return
	}
	if d.has(index) {
		return
	}
	if pieceStoreBytes.Load()+size > pieceStoreQuota {
		enforcePieceStoreQuota()
		if pieceStoreBytes.Load()+size > pieceStoreQuota {
			return // full of loaded torrents; RAM-only for now
		}
	}
	if d.closed.Load() {
		return
	}
	if _, err := d.data.WriteAt(buf[:size], int64(index)*d.pieceLength); err != nil {
		log.TLogln("[PieceStore] write", d.hash, index, err)
		return
	}
	// Data before the completion mark: a crash in between leaves the piece absent, never corrupt.
	if _, err := d.done.WriteAt([]byte{1}, int64(index)); err != nil {
		return
	}
	d.mu.Lock()
	d.complete[index] = 1
	d.mu.Unlock()
	pieceStoreBytes.Add(size)
}

func (d *diskTorrent) forget(index int) {
	if d == nil || index < 0 || index >= len(d.complete) {
		return
	}
	d.mu.Lock()
	was := d.complete[index] == 1
	d.complete[index] = 0
	d.mu.Unlock()
	if was {
		_, _ = d.done.WriteAt([]byte{0}, int64(index))
	}
}

func (d *diskTorrent) readAt(index int, b []byte, off int64) (int, error) {
	size := d.pieceSize(index)
	if off >= size {
		return 0, nil
	}
	if int64(len(b)) > size-off {
		b = b[:size-off]
	}
	d.touch()
	return d.data.ReadAt(b, int64(index)*d.pieceLength+off)
}

// touch bumps the LRU clock (the .done mtime), at most once a minute.
func (d *diskTorrent) touch() {
	now := time.Now()
	if now.Unix()-d.lastTouch.Load() < 60 {
		return
	}
	d.lastTouch.Store(now.Unix())
	_ = os.Chtimes(d.done.Name(), now, now)
}

func (d *diskTorrent) close() {
	if d == nil {
		return
	}
	d.closed.Store(true)
	pieceStoreOpen.Delete(d.hash)
	// A queued write racing this close fails on the closed file and is dropped (piece absent,
	// never half-marked: the completion byte is written only after the data succeeds).
	d.data.Close()
	d.done.Close()
}

// storeUsage is the allocated size of every piece file (sparse files count only written blocks).
func storeUsage() int64 {
	var total int64
	entries, _ := os.ReadDir(pieceStoreDir)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), piecesSuffix) {
			total += allocated(filepath.Join(pieceStoreDir, e.Name()))
		}
	}
	return total
}

// enforcePieceStoreQuota evicts whole unloaded torrents, least recently used first,
// until usage is under 90% of the quota.
func enforcePieceStoreQuota() {
	if pieceStoreDir == "" {
		return
	}
	used := storeUsage()
	pieceStoreBytes.Store(used)
	if used <= pieceStoreQuota {
		return
	}
	type entry struct {
		hash  string
		size  int64
		mtime int64
	}
	var cands []entry
	entries, _ := os.ReadDir(pieceStoreDir)
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, piecesSuffix) {
			continue
		}
		hash := strings.TrimSuffix(name, piecesSuffix)
		if _, loaded := pieceStoreOpen.Load(hash); loaded {
			continue
		}
		var mtime int64
		if fi, err := os.Stat(filepath.Join(pieceStoreDir, hash+doneSuffix)); err == nil {
			mtime = fi.ModTime().Unix()
		}
		cands = append(cands, entry{hash, allocated(filepath.Join(pieceStoreDir, name)), mtime})
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].mtime < cands[j].mtime })
	target := pieceStoreQuota / 10 * 9
	for _, c := range cands {
		if used <= target {
			break
		}
		os.Remove(filepath.Join(pieceStoreDir, c.hash+doneSuffix))
		os.Remove(filepath.Join(pieceStoreDir, c.hash+piecesSuffix))
		used -= c.size
		log.TLogln("[PieceStore] evicted", c.hash, c.size>>20, "MB (LRU)")
	}
	pieceStoreBytes.Store(used)
}
