package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fuse"
	"gostream/internal/gostorm/torr"
	"gostream/internal/warmup"
)

// Foreground reads never queue behind the long-lived speculative pump slots.
// The budget includes admission, rate limiting, followers, and piece fetching.
var demandSlots = make(chan struct{}, 8)
var demandPolicy = torr.DefaultReadPolicy()

type fetchFlight struct {
	done   chan struct{}
	budget *torr.ReadBudget
	data   []byte
	err    error
}

func readErrno(err error) syscall.Errno {
	switch torr.ReadCause(err) {
	case "complete", "eof":
		return 0
	case "cancelled":
		return syscall.EINTR
	case "invalid_range":
		return syscall.EINVAL
	case "not_loaded", "file_missing":
		return syscall.ENOENT
	case "deadline", "no_progress", "progressing_slow", "busy", "metadata_pending":
		return syscall.ETIMEDOUT
	default:
		return syscall.EIO
	}
}

func (h *MkvHandle) Read(fuseCtx context.Context, dest []byte, off int64) (result fuse.ReadResult, errno syscall.Errno) {
	started := time.Now()
	requested := len(dest)
	budget := torr.NewReadBudget(fuseCtx, demandPolicy)
	defer budget.Close()
	var terminal error
	n := 0
	h.mu.Lock()
	hash, fileID := h.hash, h.fileID
	sequence := h.playerActivity.BeginRead(off, started)
	sequential := off == atomic.LoadInt64(&h.lastOff)+int64(h.lastLen)
	h.lastActivityTime = started
	h.lastLen, h.lastTime = len(dest), started
	touchActivity := started.Sub(h.lastGlobalUpdate) > time.Minute
	if touchActivity {
		h.lastGlobalUpdate = started
	}
	h.mu.Unlock()
	if touchActivity && globalCleanupManager != nil {
		globalCleanupManager.UpdateActivity(h.path)
	}
	defer func() {
		torr.RecordRead(hash, fileID, off, requested, n, terminal)
		h.mu.Lock()
		h.playerActivity.EndRead(sequence, n, time.Now())
		h.mu.Unlock()
		globalProfilingStats.RecordRead(&ReadTiming{StartTime: started, TotalTime: time.Since(started), BytesRead: n})
	}()
	finish := func(got int, err error) (fuse.ReadResult, syscall.Errno) {
		n, terminal = got, err
		// FUSE cannot return data and errno together. Preserve partial verified data;
		// the typed observation retains its terminal cause for the controller.
		if got > 0 || err == nil || errors.Is(err, io.EOF) {
			return fuse.ReadResultData(dest[:got]), 0
		}
		return nil, readErrno(err)
	}
	if err := budget.ErrCause(); err != nil {
		return finish(0, err)
	}
	if off < 0 || off > h.size {
		return finish(0, &torr.ReadError{Cause: "invalid_range", Err: syscall.EINVAL})
	}
	if len(dest) == 0 {
		return finish(0, nil)
	}
	if off == h.size {
		return finish(0, io.EOF)
	}
	dest = dest[:min(int64(len(dest)), h.size-off)]
	atomic.StoreInt64(&h.lastOff, off)
	if off >= warmup.FileSize {
		h.state.Store(stateStreaming)
	}
	if val, ok := playbackRegistry.Load(h.path); ok {
		ps := val.(*PlaybackState)
		ps.mu.Lock()
		ps.ReadCount++
		ps.LastReadAt = started
		if off > 2<<20 && off < h.size-tailProbeZoneSize(h.size) {
			ps.LastSeekOff = off
		}
		ps.mu.Unlock()
	}
	cached := func(got int) (fuse.ReadResult, syscall.Errno) {
		var err error
		if got < requested && off+int64(got) == h.size {
			err = io.EOF
		}
		return finish(got, err)
	}
	if warmup.DiskWarmup != nil && hash != "" {
		if got, _ := warmup.DiskWarmup.ReadAt(hash, fileID, dest, off); got > 0 {
			return cached(got)
		}
		if got, _ := warmup.DiskWarmup.ReadTail(hash, fileID, dest, off, h.size); got > 0 {
			return cached(got)
		}
	}
	if got := raCache.CopyTo(h.path, off, off+int64(len(dest))-1, dest); got > 0 {
		return cached(got)
	}

	// Every cache miss owns demand, including a first read on a secondary handle.
	// Stop the existing blocking pump *before* waiting for admission. On release
	// the pump follows the latest explicit range, not max(handle offsets).
	if val, ok := activePumps.Load(h.path); ok {
		ps := val.(*NativePumpState)
		ps.demandMu.Lock()
		ps.demands++
		ps.demandOff = off
		atomic.StoreInt64(&ps.playerOff, off)
		ps.demandSeq++
		if ps.readCancel != nil {
			ps.readCancel()
		}
		ps.demandMu.Unlock()
		defer func() { ps.demandMu.Lock(); ps.demands--; ps.demandMu.Unlock() }()
	}
	key := fmt.Sprintf("%s:%d:%d:%d", hash, fileID, off, len(dest))
	flight := &fetchFlight{done: make(chan struct{}), budget: budget}
	if existing, loaded := inFlightFetches.LoadOrStore(key, flight); loaded {
		leader := existing.(*fetchFlight)
		budget.Track(leader.budget.Progress)
		select {
		case <-budget.Done():
			return finish(0, budget.ErrCause())
		case <-leader.done:
			fetchFlightDedupCount.Add(1)
			return finish(copy(dest, leader.data), leader.err)
		}
	}
	defer func() {
		flight.data = append([]byte(nil), dest[:n]...)
		flight.err = terminal
		close(flight.done)
		inFlightFetches.CompareAndDelete(key, flight)
	}()
	select {
	case demandSlots <- struct{}{}:
		defer func() { <-demandSlots }()
	case <-budget.Done():
		return finish(0, budget.ErrCause())
	}
	if !sequential && len(dest) < int(gc().StreamingThreshold) && globalRateLimiter != nil {
		if err := globalRateLimiter.Acquire(budget.Context); err != nil {
			if cause := budget.ErrCause(); cause != nil {
				err = cause
			}
			return finish(0, err)
		}
	}
	if nativeBridge == nil {
		return finish(0, &torr.ReadError{Cause: "not_loaded", Err: syscall.ENOENT})
	}
	got, err := nativeBridge.FetchBlockContext(budget.Context, hash, fileID, off, dest)
	if got > 0 {
		raCache.Put(h.path, off, off+int64(got)-1, dest[:got])
		if globalCleanupManager != nil {
			globalCleanupManager.UpdateOffset(h.path, off, got)
		}
		if warmup.DiskWarmup != nil {
			warmup.DiskWarmup.WriteChunk(hash, fileID, dest[:got], off)
		}
	}
	if err == nil && got < requested && off+int64(got) == h.size {
		err = io.EOF
	}
	return finish(got, err)
}
