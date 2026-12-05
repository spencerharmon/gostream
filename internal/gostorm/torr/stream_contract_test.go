package torr_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"gostream/internal/gostorm/settings"
	"gostream/internal/gostorm/torr"
	"gostream/internal/testtorrent"
)

func TestStreamMissingFileStatus(t *testing.T) {
	old := settings.BTsets
	settings.BTsets = &settings.BTSets{}
	t.Cleanup(func() { settings.BTsets = old })
	f := testtorrent.New(t, true)
	rec := httptest.NewRecorder()
	err := f.Torrent.Stream(999, httptest.NewRequest("GET", "/stream", nil), rec)
	if rec.Code != http.StatusNotFound || err == nil {
		t.Fatalf("missing file: HTTP %d err=%v", rec.Code, err)
	}
}
func TestStreamRangesAndCancellation(t *testing.T) {
	f := testtorrent.New(t, true)
	off := int64(testtorrent.FileSize - 23)
	if err := f.Fill(off, 23); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/stream", nil)
	req.Header.Set("Range", "bytes=8388585-8388650")
	rec := httptest.NewRecorder()
	if err := f.Torrent.Stream(f.FileID, req, rec); err != nil {
		t.Fatal(err)
	}
	if rec.Code != 206 || !bytes.Equal(rec.Body.Bytes(), f.Expected(off, 23)) {
		t.Fatalf("EOF body/status: %d %q", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest("GET", "/stream", nil)
	req.Header.Set("Range", "bytes=9000000-")
	rec = httptest.NewRecorder()
	err := f.Torrent.Stream(f.FileID, req, rec)
	if rec.Code != 416 || torr.ReadCause(err) != "invalid_range" {
		t.Fatalf("invalid %d %v", rec.Code, err)
	}
	old := settings.MaxSize
	settings.MaxSize = 1
	rec = httptest.NewRecorder()
	err = f.Torrent.Stream(f.FileID, httptest.NewRequest("GET", "/stream", nil), rec)
	settings.MaxSize = old
	if rec.Code != 403 || torr.ReadCause(err) != "forbidden" {
		t.Fatalf("forbidden %d %v", rec.Code, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	req = httptest.NewRequest("GET", "/stream", nil).WithContext(ctx)
	req.Header.Set("Range", "bytes=4194304-4198400")
	rec = httptest.NewRecorder()
	started := time.Now()
	err = f.Torrent.Stream(f.FileID, req, rec)
	if torr.ReadCause(err) != "deadline" || rec.Body.Len() != 0 || time.Since(started) > time.Second {
		t.Fatalf("timeout body=%d err=%v", rec.Body.Len(), err)
	}
	req = httptest.NewRequest("GET", "/stream", nil)
	req.Header.Set("Range", "bytes=8388585-8388650")
	writeErr := errors.New("downstream HTTP write failed")
	failed := &failingResponse{ResponseRecorder: httptest.NewRecorder(), err: writeErr}
	if err := f.Torrent.Stream(f.FileID, req, failed); !errors.Is(err, writeErr) {
		t.Fatalf("swallowed response write failure: %v", err)
	}
	// Error responses can no longer become native media bytes: the bridge calls
	// ReadRange directly and never consumes any HTTP response writer/body.
}

type failingResponse struct {
	*httptest.ResponseRecorder
	err error
}

func (w *failingResponse) Write([]byte) (int, error) { return 0, w.err }
