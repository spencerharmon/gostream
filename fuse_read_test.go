package main

import (
	"bytes"
	"context"
	"fmt"
	"sync"
	"syscall"
	"testing"
	"time"

	"gostream/internal/config"
	"gostream/internal/gostorm/native"
	"gostream/internal/gostorm/settings"
	"gostream/internal/gostorm/torr"
	"gostream/internal/ratelimit"
	"gostream/internal/testtorrent"
)

func fuseFixture(t *testing.T, multi bool) (*testtorrent.Fixture, *MkvHandle) {
	t.Helper()
	return fuseFixtureSized(t, multi, testtorrent.FileSize)
}

func fuseFixtureSized(t *testing.T, multi bool, size int64) (*testtorrent.Fixture, *MkvHandle) {
	t.Helper()
	oldCfg, oldCache, oldSettings, oldClient := gc(), raCache, settings.BTsets, nativeBridge
	oldPolicy, oldSlots, oldMaster, oldPool, oldRate := demandPolicy, demandSlots, masterDataSemaphore, readBufferPool, globalRateLimiter
	settings.BTsets = &settings.BTSets{}
	globalConfig.Store(&config.Config{ReadAheadBase: testtorrent.PieceSize, ReadAheadBudget: 1 << 20, MasterConcurrencyLimit: 16, StreamingThreshold: 128 << 10})
	raCache = newReadAheadCache()
	demandPolicy = torr.ReadPolicy{Max: time.Second, Idle: 250 * time.Millisecond, Poll: 5 * time.Millisecond}
	demandSlots = make(chan struct{}, 2)
	masterDataSemaphore = make(chan struct{}, 16)
	readBufferPool = &sync.Pool{New: func() any { b := make([]byte, testtorrent.PieceSize); return &b }}
	globalRateLimiter = nil
	f := testtorrent.NewSized(t, multi, size)
	nativeBridge = native.NewNativeClientWithLookup(f.Lookup, demandPolicy)
	h := &MkvHandle{hash: f.Hash, fileID: f.FileID, path: fmt.Sprintf("/media/%v.mkv", multi), size: size, lastOff: -1, lastActivityTime: time.Now(), lastGlobalUpdate: time.Now()}
	t.Cleanup(func() {
		globalConfig.Store(oldCfg)
		raCache = oldCache
		settings.BTsets = oldSettings
		nativeBridge = oldClient
		demandPolicy, demandSlots, masterDataSemaphore, readBufferPool, globalRateLimiter = oldPolicy, oldSlots, oldMaster, oldPool, oldRate
	})
	return f, h
}
func waitFor(t *testing.T, fn func() bool) {
	t.Helper()
	end := time.Now().Add(time.Second)
	for !fn() {
		if time.Now().After(end) {
			t.Fatal("condition did not converge")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestFUSESecondaryDemandOwnsHeadPump(t *testing.T) {
	for _, multi := range []bool{false, true} {
		t.Run(fmt.Sprint(multi), func(t *testing.T) {
			f, h := fuseFixture(t, multi)
			if err := f.Fill(0, 1<<20); err != nil {
				t.Fatal(err)
			}
			h.hasSlot = true
			h.nativeReader = nativeBridge.NewStreamReader(f.Hash, f.FileID, h.size)
			ctx, cancel := context.WithCancel(context.Background())
			ps := &NativePumpState{reader: h.nativeReader, cancel: cancel, path: h.path, refCount: 1}
			activePumps.Store(h.path, ps)
			masterDataSemaphore <- struct{}{}
			pumpDone := make(chan struct{})
			go func() { defer close(pumpDone); h.nativePump(ctx, 0, ps) }()
			t.Cleanup(func() {
				cancel()
				select {
				case <-pumpDone:
				case <-time.After(2 * time.Second):
					t.Error("pump failed to join")
				}
				activePumps.Delete(h.path)
			})
			waitFor(t, func() bool { return raCache.contiguousEnd(h.path, 0, h.size) >= 1<<20 })
			other := &MkvHandle{hash: f.Hash, fileID: f.FileID, path: h.path, size: h.size, lastOff: -1, lastActivityTime: time.Now()}
			other.startNativePump(f.Hash, f.FileID)
			if other.isPrimaryHandle || other.nativeReader != h.nativeReader {
				t.Fatal("fixture did not attach secondary handle")
			}
			off := int64(3<<20) + 123
			data := make([]byte, 64<<10)
			done := make(chan syscall.Errno, 1)
			go func() {
				res, errno := other.Read(context.Background(), data, off)
				if errno == 0 && res.Size() != len(data) {
					done <- syscall.EIO
				} else {
					done <- errno
				}
			}()
			piece := int((f.FileOffset + off) / testtorrent.PieceSize)
			waitFor(t, func() bool { return f.Engine.PieceState(piece).Priority != 0 })
			ps.demandMu.Lock()
			demandOff, demands := ps.demandOff, ps.demands
			ps.demandMu.Unlock()
			if demandOff != off || demands != 1 {
				t.Fatalf("shared seek %d demands=%d", demandOff, demands)
			}
			headPiece := int((f.FileOffset + (1 << 20)) / testtorrent.PieceSize)
			waitFor(t, func() bool { return f.Engine.PieceState(headPiece).Priority == 0 })
			if err := f.Fill(off, int64(len(data))); err != nil {
				t.Fatal(err)
			}
			select {
			case errno := <-done:
				if errno != 0 {
					t.Fatal(errno)
				}
			case <-time.After(time.Second):
				t.Fatal("demand blocked")
			}
			if !bytes.Equal(data, f.Expected(off, len(data))) {
				t.Fatal("wrong file-relative bytes")
			}
			observation := torr.LastRead(f.Hash)
			if observation == nil || observation.Cause != "complete" || observation.FileID != f.FileID || observation.Offset != off || observation.Length != len(data) || time.Since(observation.ObservedAt) > time.Second {
				t.Fatalf("observation %+v", observation)
			}
		})
	}
}

func TestFUSECancellationWaitsAndRepeatedFailures(t *testing.T) {
	f, h := fuseFixture(t, false)
	for _, stage := range []string{"slot", "rate", "fetch", "dedup"} {
		t.Run(stage, func(t *testing.T) {
			off := int64(4 << 20)
			var leaderCancel context.CancelFunc
			var leaderDone chan struct{}
			switch stage {
			case "slot":
				for i := 0; i < cap(demandSlots); i++ {
					demandSlots <- struct{}{}
				}
			case "rate":
				globalRateLimiter = ratelimit.NewRateLimiter(0, time.Hour)
			case "dedup":
				ctx, cancel := context.WithCancel(context.Background())
				leaderCancel = cancel
				leaderDone = make(chan struct{})
				go func() { defer close(leaderDone); h.Read(ctx, make([]byte, 4096), off) }()
				waitFor(t, func() bool { return f.Engine.PieceState(int(off/testtorrent.PieceSize)).Priority != 0 })
			}
			ctx, cancel := context.WithCancel(context.Background())
			timer := time.AfterFunc(30*time.Millisecond, cancel)
			started := time.Now()
			_, errno := h.Read(ctx, make([]byte, 4096), off)
			timer.Stop()
			cancel()
			if errno != syscall.EINTR || time.Since(started) > 500*time.Millisecond {
				t.Fatalf("%s errno=%v elapsed=%v", stage, errno, time.Since(started))
			}
			obs := torr.LastRead(f.Hash)
			if obs.Cause != "cancelled" || obs.Offset != off {
				t.Fatalf("%s %+v", stage, obs)
			}
			if leaderCancel != nil {
				if f.Engine.PieceState(int(off/testtorrent.PieceSize)).Priority == 0 {
					t.Fatal("follower cancelled leader")
				}
				leaderCancel()
				<-leaderDone
			}
			if stage == "slot" {
				for len(demandSlots) > 0 {
					<-demandSlots
				}
			}
			if stage == "rate" {
				globalRateLimiter.Stop()
				globalRateLimiter = nil
			}
			if len(demandSlots) != 0 {
				t.Fatalf("slots leaked: %d", len(demandSlots))
			}
			inFlightFetches.Range(func(k, v any) bool { t.Errorf("flight leaked %v", k); return true })
		})
	}
	// Exhausted admission is not evidence of a dead swarm.
	for i := 0; i < cap(demandSlots); i++ {
		demandSlots <- struct{}{}
	}
	_, busyErrno := h.Read(context.Background(), make([]byte, 4096), 5<<20)
	for len(demandSlots) > 0 {
		<-demandSlots
	}
	if obs := torr.LastRead(f.Hash); busyErrno != syscall.ETIMEDOUT || obs.Cause != "busy" {
		t.Fatalf("admission mislabeled %v %+v", busyErrno, obs)
	}
	for i := 0; i < 4; i++ {
		started := time.Now()
		_, errno := h.Read(context.Background(), make([]byte, 4096), 6<<20)
		if errno != syscall.ETIMEDOUT || time.Since(started) > 600*time.Millisecond {
			t.Fatalf("no progress: %v (%v)", errno, time.Since(started))
		}
		if obs := torr.LastRead(f.Hash); obs.Cause != "no_progress" || obs.Bytes != 0 {
			t.Fatalf("%+v", obs)
		}
		if len(demandSlots) != 0 {
			t.Fatal("failure leaked slot")
		}
	}
}

func TestFUSECancelledCacheAndEOF(t *testing.T) {
	f, h := fuseFixture(t, false)
	h.hasSlot = true
	raCache.Put(h.path, 0, 3, []byte("head"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, errno := h.Read(ctx, make([]byte, 4), 0); errno != syscall.EINTR {
		t.Fatalf("cancelled cached read: %v", errno)
	}
	if _, errno := h.Read(context.Background(), make([]byte, 4), -1); errno != syscall.EINVAL {
		t.Fatalf("negative offset %v", errno)
	}
	if err := f.Fill(testtorrent.FileSize-10, 10); err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 40)
	res, errno := h.Read(context.Background(), data, testtorrent.FileSize-10)
	if errno != 0 || res.Size() != 10 || !bytes.Equal(data[:10], f.Expected(testtorrent.FileSize-10, 10)) {
		t.Fatalf("short EOF %v %v", res, errno)
	}
	if obs := torr.LastRead(f.Hash); obs.Cause != "eof" || obs.Length != 40 || obs.Bytes != 10 {
		t.Fatalf("EOF %+v", obs)
	}
}
