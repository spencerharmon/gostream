package torr

import (
	"context"
	"errors"
	"io"
	"sort"
	"sync"
	"time"

	"github.com/anacrolix/torrent"
	utils "gostream/internal/gostorm/utils"
)

// ReadError is a machine-readable terminal cause, not a candidate-selection policy.
type ReadError struct {
	Cause string
	Err   error
}

func (e *ReadError) Error() string { return e.Cause + ": " + e.Err.Error() }
func (e *ReadError) Unwrap() error { return e.Err }
func ReadCause(err error) string {
	var typed *ReadError
	switch {
	case err == nil:
		return "complete"
	case errors.As(err, &typed):
		return typed.Cause
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	case errors.Is(err, io.EOF):
		return "eof"
	default:
		return "io_error"
	}
}
func readError(cause string) error { return &ReadError{cause, errors.New(cause)} }

// ReadPolicy bounds the ENTIRE operation; Idle only resets for new bytes in the
// demanded pieces, never for a cached head, peers, or aggregate torrent traffic.
type ReadPolicy struct{ Max, Idle, Poll time.Duration }

func DefaultReadPolicy() ReadPolicy {
	return ReadPolicy{45 * time.Second, 12 * time.Second, 250 * time.Millisecond}
}
func (p ReadPolicy) normalized() ReadPolicy {
	d := DefaultReadPolicy()
	if p.Max <= 0 {
		p.Max = d.Max
	}
	if p.Idle <= 0 {
		p.Idle = d.Idle
	}
	if p.Poll <= 0 {
		p.Poll = d.Poll
	}
	return p
}

// ReadBudget joins its watcher on Close. The actual torrent ReadContext receives
// this context; no pipe or detached goroutine can outlive a caller's return.
type ReadBudget struct {
	context.Context
	cancel               context.CancelCauseFunc
	done                 chan struct{}
	mu                   sync.Mutex
	progress             func() (int64, int64)
	downloaded, verified int64
	waitingCause         string
}
type readBudgetKey struct{}

func NewReadBudget(parent context.Context, policy ReadPolicy) *ReadBudget {
	p := policy.normalized()
	ctx, cancel := context.WithCancelCause(parent)
	b := &ReadBudget{cancel: cancel, done: make(chan struct{}), waitingCause: "busy"}
	b.Context = context.WithValue(ctx, readBudgetKey{}, b)
	go func() {
		defer close(b.done)
		timer := time.NewTimer(p.Max)
		defer timer.Stop()
		tick := time.NewTicker(p.Poll)
		defer tick.Stop()
		last := time.Now()
		progressed := false
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				b.mu.Lock()
				cause := b.waitingCause
				b.mu.Unlock()
				if progressed {
					cause = "progressing_slow"
				}
				cancel(readError(cause))
				return
			case now := <-tick.C:
				b.mu.Lock()
				if b.progress != nil {
					d, v := b.progress()
					if d > b.downloaded || v > b.verified {
						last = now
						progressed = true
					}
					b.downloaded = max(b.downloaded, d)
					b.verified = max(b.verified, v)
				}
				cause := b.waitingCause
				b.mu.Unlock()
				if now.Sub(last) >= p.Idle {
					cancel(readError(cause))
					return
				}
			}
		}
	}()
	return b
}
func (b *ReadBudget) Track(progress func() (int64, int64)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.waitingCause = "no_progress"
	b.progress = progress
	b.downloaded, b.verified = progress()
}
func (b *ReadBudget) Waiting(cause string) { b.mu.Lock(); defer b.mu.Unlock(); b.waitingCause = cause }
func (b *ReadBudget) Progress() (int64, int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.downloaded, b.verified
}
func (b *ReadBudget) Close()          { b.cancel(context.Canceled); <-b.done }
func (b *ReadBudget) ErrCause() error { return context.Cause(b.Context) }

// ReadFile resolves the same natural-sort, one-based IDs used by Status(),
// without Status's peer enumeration or GotInfo's uncancellable metadata wait.
func (t *Torrent) ReadFile(ctx context.Context, fileID int) (*torrent.File, error) {
	if t == nil || t.Torrent == nil {
		return nil, readError("not_loaded")
	}
	select {
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	case <-t.Torrent.Closed():
		return nil, readError("not_loaded")
	case <-t.Torrent.GotInfo():
	}
	files := t.Files()
	sort.Slice(files, func(i, j int) bool { return utils.CompareStrings(files[i].Path(), files[j].Path()) })
	if fileID <= 0 || fileID > len(files) {
		return nil, readError("file_missing")
	}
	return files[fileID-1], nil
}

type rangeReader interface {
	io.ReadSeeker
	ReadContext(context.Context, []byte) (int, error)
}

type backgroundReadKey struct{}

func WithBackgroundRead(ctx context.Context) context.Context {
	return context.WithValue(ctx, backgroundReadKey{}, true)
}

func (t *Torrent) rangeReader(file *torrent.File, background bool) (rangeReader, func()) {
	if r := t.NewReader(file); r != nil {
		// Demand is strict/verified, with no speculative ahead window.
		r.SetReadahead(0)
		if background {
			r.SetBackground()
		}
		return r, func() { t.CloseReader(r) }
	}
	r := file.NewReader()
	r.SetReadahead(0)
	if background {
		r.SetBackground()
	}
	return r, func() { r.Close() }
}

func (t *Torrent) ReadRange(ctx context.Context, fileID int, off int64, dest []byte, policy ReadPolicy) (int, error) {
	budget, ok := ctx.Value(readBudgetKey{}).(*ReadBudget)
	if !ok {
		budget = NewReadBudget(ctx, policy)
		defer budget.Close()
	}
	readCtx := budget.Context
	if ok {
		readCtx = ctx
	}
	if off < 0 || int64(len(dest)) > int64(^uint64(0)>>1)-off {
		return 0, readError("invalid_range")
	}
	budget.Waiting("metadata_pending")
	file, err := t.ReadFile(readCtx, fileID)
	if err != nil {
		return 0, err
	}
	if off > file.Length() {
		return 0, readError("invalid_range")
	}
	if len(dest) == 0 {
		return 0, nil
	}
	if off == file.Length() {
		return 0, io.EOF
	}
	want := min(int64(len(dest)), file.Length()-off)
	budget.Track(func() (int64, int64) { return t.Torrent.RangeProgress(file.Offset()+off, want) })
	background, _ := ctx.Value(backgroundReadKey{}).(bool)
	r, closeReader := t.rangeReader(file, background)
	defer closeReader()
	if _, err = r.Seek(off, io.SeekStart); err != nil {
		return 0, err
	}
	n := 0
	for int64(n) < want {
		if err = context.Cause(readCtx); err != nil {
			return n, err
		}
		got, readErr := r.ReadContext(readCtx, dest[n:want])
		n += got
		if readErr != nil {
			if cause := context.Cause(readCtx); cause != nil {
				return n, cause
			}
			if errors.Is(readErr, io.EOF) {
				if int64(n) == want {
					break
				}
				return n, io.ErrUnexpectedEOF
			}
			return n, readErr
		}
		if got == 0 {
			return n, io.ErrNoProgress
		}
	}
	if n < len(dest) {
		return n, io.EOF
	}
	return n, nil
}

// ReadObservation is the last terminal demanded read for a hash. Nil means no
// observation, not success/zero. Requested offsets are always file-relative.
type ReadObservation struct {
	Cause      string    `json:"cause"`
	FileID     int       `json:"file_id"`
	Offset     int64     `json:"offset"`
	Length     int       `json:"length"`
	Bytes      int       `json:"bytes"`
	ObservedAt time.Time `json:"observed_at"`
}

// Bounded process-local history, including unloaded hashes. Polling never wakes
// torrents or refreshes observations. Background pump reads do not overwrite it.
var readHistory = struct {
	sync.Mutex
	entries map[string]ReadObservation
}{entries: make(map[string]ReadObservation)}

func RecordRead(hash string, fileID int, off int64, length, n int, err error) {
	readHistory.Lock()
	defer readHistory.Unlock()
	if len(readHistory.entries) >= 1024 {
		var oldest string
		var at time.Time
		for k, v := range readHistory.entries {
			if oldest == "" || v.ObservedAt.Before(at) {
				oldest, at = k, v.ObservedAt
			}
		}
		delete(readHistory.entries, oldest)
	}
	readHistory.entries[hash] = ReadObservation{ReadCause(err), fileID, off, length, n, time.Now().UTC()}
}
func LastRead(hash string) *ReadObservation {
	readHistory.Lock()
	defer readHistory.Unlock()
	v, ok := readHistory.entries[hash]
	if !ok {
		return nil
	}
	return &v
}
