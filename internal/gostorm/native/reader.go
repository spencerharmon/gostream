package native

import (
	"context"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"gostream/internal/gostorm/torr"
)

// NewNativeClientWithLookup embeds the bridge in another engine or an offline
// fixture. The lookup must be concurrency-safe and must not wake unloaded hashes.
func NewNativeClientWithLookup(lookup func(string) *torr.Torrent, policy torr.ReadPolicy) *NativeClient {
	c := NewNativeClient()
	c.lookup = lookup
	c.policy = policy
	return c
}
func (c *NativeClient) FetchBlock(hash string, fileID int, offset int64, p []byte) (int, error) {
	return c.FetchBlockContext(context.Background(), hash, fileID, offset, p)
}
func (c *NativeClient) FetchBlockContext(ctx context.Context, hash string, fileID int, offset int64, p []byte) (int, error) {
	lookup := c.lookup
	if lookup == nil {
		lookup = torr.LoadedTorrent
	}
	return lookup(hash).ReadRange(ctx, fileID, offset, p, c.policy)
}
func (c *NativeClient) NewStreamReader(hash string, fileID int, totalSize int64) *NativeReader {
	r := &NativeReader{client: c, hash: hash, fileID: fileID, gate: make(chan struct{}, 1)}
	r.lastActivity.Store(time.Now().UnixNano())
	return r
}

// NativeReader owns at most one direct verified range read. Interrupt cancels
// that actual reader, not just a consumer-side pipe. There is no HTTP adapter.
type NativeReader struct {
	client       *NativeClient
	hash         string
	fileID       int
	gate         chan struct{}
	mu           sync.Mutex
	cancel       context.CancelCauseFunc
	closed       bool
	lastActivity atomic.Int64
}

var ErrInterrupted = &torr.ReadError{Cause: "cancelled", Err: context.Canceled}

func (r *NativeReader) ReadAt(p []byte, off int64) (int, error) {
	return r.ReadAtContext(context.Background(), p, off)
}
func (r *NativeReader) ReadAtContext(parent context.Context, p []byte, off int64) (int, error) {
	// Serialize with a cancellable gate, not a mutex held during a blocking read.
	budget := torr.NewReadBudget(parent, r.client.policy)
	defer budget.Close()
	ctx, cancel := context.WithCancelCause(budget.Context)
	defer cancel(context.Canceled)
	select {
	case r.gate <- struct{}{}:
		defer func() { <-r.gate }()
	case <-ctx.Done():
		return 0, context.Cause(ctx)
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return 0, io.ErrClosedPipe
	}
	r.cancel = cancel
	r.mu.Unlock()
	defer func() { r.mu.Lock(); r.cancel = nil; r.mu.Unlock() }()
	r.lastActivity.Store(time.Now().UnixNano())
	return r.client.FetchBlockContext(torr.WithBackgroundRead(ctx), r.hash, r.fileID, off, p)
}
func (r *NativeReader) Interrupt() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cancel != nil {
		r.cancel(ErrInterrupted)
	}
}
func (r *NativeReader) Close() error {
	r.mu.Lock()
	r.closed = true
	if r.cancel != nil {
		r.cancel(context.Canceled)
	}
	r.mu.Unlock()
	// Closing must join the active reader so its torrent priorities are released.
	r.gate <- struct{}{}
	<-r.gate
	return nil
}
func (r *NativeReader) IsIdle(d time.Duration) bool {
	return time.Since(time.Unix(0, r.lastActivity.Load())) > d
}
