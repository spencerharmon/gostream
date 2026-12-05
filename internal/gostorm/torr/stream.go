package torr

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/anacrolix/torrent"
	mt "gostream/internal/gostorm/mimetype"
	sets "gostream/internal/gostorm/settings"
)

var activeStreams int32

// ctxReader preserves ServeContent's read error (which ServeContent otherwise
// drops after writing headers) and binds cancellation to the actual piece wait.
type ctxReader struct {
	rangeReader
	ctx       context.Context
	file      *torrent.File
	offset    atomic.Int64
	delivered atomic.Int64
	err       error
}

func (r *ctxReader) Read(p []byte) (int, error) {
	n, err := r.rangeReader.ReadContext(r.ctx, p)
	r.offset.Add(int64(n))
	r.delivered.Add(int64(n))
	if err != nil && !errors.Is(err, io.EOF) {
		r.err = err
	}
	return n, err
}
func (r *ctxReader) Seek(off int64, whence int) (int64, error) {
	n, err := r.rangeReader.Seek(off, whence)
	if err == nil {
		r.offset.Store(n)
	}
	return n, err
}
func (r *ctxReader) progress() (int64, int64) {
	off := r.offset.Load()
	d, v := r.file.Torrent().RangeProgress(r.file.Offset()+off, min(32<<10, r.file.Length()-off))
	n := r.delivered.Load()
	return n + d, n + v
}

type contextResponseWriter struct {
	http.ResponseWriter
	ctx    context.Context
	status int
	err    error
}

func (w *contextResponseWriter) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}
func (w *contextResponseWriter) Write(p []byte) (int, error) {
	if err := context.Cause(w.ctx); err != nil {
		return 0, err
	}
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	n, err := w.ResponseWriter.Write(p)
	if err != nil {
		w.err = err
	}
	return n, err
}

func (t *Torrent) Stream(fileID int, req *http.Request, resp http.ResponseWriter) error {
	atomic.AddInt32(&activeStreams, 1)
	defer atomic.AddInt32(&activeStreams, -1)
	budget := NewReadBudget(req.Context(), DefaultReadPolicy())
	defer budget.Close()
	budget.Waiting("metadata_pending")
	file, err := t.ReadFile(budget.Context, fileID)
	if err != nil {
		status := http.StatusNotFound
		if ReadCause(err) == "deadline" || ReadCause(err) == "no_progress" || ReadCause(err) == "metadata_pending" {
			status = http.StatusGatewayTimeout
		}
		http.Error(resp, ReadCause(err), status)
		return err
	}
	if int64(sets.MaxSize) > 0 && file.Length() > int64(sets.MaxSize) {
		err = &ReadError{Cause: "forbidden", Err: fmt.Errorf("file exceeds maximum size")}
		http.Error(resp, err.Error(), http.StatusForbidden)
		return err
	}
	reader, closeReader := t.rangeReader(file, false)
	defer closeReader()
	bound := &ctxReader{rangeReader: reader, ctx: budget.Context, file: file}
	budget.Track(bound.progress)
	// Avoid ServeContent sniffing the head before it seeks to a demanded middle.
	resp.Header().Set("Content-Type", "application/octet-stream")
	if mime, err := mt.MimeTypeByPath(file.Path()); err == nil && mime.IsMedia() {
		resp.Header().Set("Content-Type", mime.String())
	}
	resp.Header().Set("ETag", fmt.Sprintf("%q", t.Hash().HexString()+"/"+file.Path()))
	resp.Header().Set("Accept-Ranges", "bytes")
	resp.Header().Set("transferMode.dlna.org", "Streaming")
	if req.Header.Get("getContentFeatures.dlna.org") != "" {
		resp.Header().Set("contentFeatures.dlna.org", "DLNA.ORG_OP=11;DLNA.ORG_CI=0;DLNA.ORG_FLAGS=01700000000000000000000000000000")
	}
	wrapped := &contextResponseWriter{ResponseWriter: resp, ctx: budget.Context}
	http.ServeContent(wrapped, req.WithContext(budget.Context), file.Path(), time.Unix(t.Timestamp, 0), bound)
	if cause := budget.ErrCause(); cause != nil {
		return cause
	}
	if wrapped.err != nil {
		return wrapped.err
	}
	if bound.err != nil {
		return bound.err
	}
	if wrapped.status >= 400 {
		cause := "http_error"
		if wrapped.status == http.StatusRequestedRangeNotSatisfiable {
			cause = "invalid_range"
		}
		return &ReadError{Cause: cause, Err: fmt.Errorf("HTTP %d", wrapped.status)}
	}
	return nil
}
