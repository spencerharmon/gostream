package testtorrent

import (
	"io"
	"sync"

	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
)

// memoryStorage is a controllable backing store, NOT a fake reader. Anacrolix
// still hashes every released piece and controls availability and priority.
type memoryStorage struct{}

func (memoryStorage) OpenTorrent(info *metainfo.Info, _ metainfo.Hash) (storage.TorrentImpl, error) {
	pieces := make([]*memoryPiece, info.NumPieces())
	for i := range pieces {
		pieces[i] = &memoryPiece{data: make([]byte, info.Piece(i).Length())}
	}
	return storage.TorrentImpl{Piece: func(p metainfo.Piece) storage.PieceImpl { return pieces[p.Index()] }, Close: func() error { return nil }}, nil
}

type memoryPiece struct {
	mu       sync.Mutex
	data     []byte
	complete bool
}

func (p *memoryPiece) ReadAt(b []byte, off int64) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := copy(b, p.data[off:])
	if n < len(b) {
		return n, io.EOF
	}
	return n, nil
}
func (p *memoryPiece) WriteAt(b []byte, off int64) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return copy(p.data[off:], b), nil
}
func (p *memoryPiece) MarkComplete() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.complete = true
	return nil
}
func (p *memoryPiece) MarkNotComplete() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.complete = false
	return nil
}
func (p *memoryPiece) Completion() storage.Completion {
	p.mu.Lock()
	defer p.mu.Unlock()
	return storage.Completion{Complete: p.complete, Ok: true}
}
