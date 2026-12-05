# Demanded read contract

Source contract, not evidence that a running image implements it. No candidate selection,
encoding substitution, or deployment changes belong to this implementation.

## Native / FUSE

`native.NativeClient.FetchBlockContext(ctx, hash, fileID, offset, dest)` calls
`torr.Torrent.ReadRange` directly. File IDs are **one-based natural-sorted IDs**, exactly
as in torrent status. Offsets are **file-relative**, including files beginning partway
through a piece in a multi-file torrent. No HTTP body/pipe adapter remains. An HTTP error
page (including 4xx/5xx) cannot enter the native byte stream.

A request has one budget encompassing foreground admission, rate limiting, exact-range
deduplication and piece waits. Defaults: **45s maximum**, **12s without new demanded-piece
progress**, sampled every **250ms**. Progress is high-water downloaded chunk bytes OR
verified bytes in the pieces intersecting this range; a cached head, another episode,
peer counts, or aggregate torrent traffic cannot extend it. Unverified progress can keep
a slow piece alive, but **only verified bytes are returned**. Progress cannot extend the
absolute cap. Caller cancellation/deadline wins when earlier. Watchers are joined before
return; actual blocking torrent readers receive the context and are closed synchronously.

FUSE requests only the caller's bytes, not an enlarged speculative chunk. Identical
`hash:fileID:offset:length` requests share a result, including partial data and its error;
a failed/cancelled leader is not silently retried by followers. A follower can cancel
without cancelling the leader. Eight foreground slots are independent of the long-lived
background pump slots; sequential streaming bypasses the metadata rate limiter.

On any uncached demand, **any handle**, including a new/secondary handle, cancels the
shared pump's actual read and publishes its explicit target. The pump pauses while
foreground demands run and then follows the most recent demand, not the largest/stalest
handle offset. Primary-handle release cannot overwrite that target. Native pump and
head/tail preload readers use `torrent.Reader.SetBackground`: their current piece has
readahead priority, below a foreground reader's `Now` priority. The old parallel warm
landing/predictive fetch paths and three-retry/EAGAIN path are removed.

FUSE cannot return bytes and errno together. A partial verified read is returned as a
short successful FUSE result, **with its actual terminal cause retained in telemetry**.
No bytes are fabricated to fill the buffer. EOF is success only at declared media EOF;
other early termination remains an error. Negative/out-of-file native ranges are invalid.

## Typed outcomes

Go callers use `torr.ReadCause(err)` and `errors.Is` for caller context errors;
`torr.ReadError` wraps an underlying error. No log parsing is necessary.

| Cause | Meaning / FUSE mapping when there are no bytes |
|---|---|
| `complete` | Entire requested range delivered / success |
| `eof` | Legitimate media end / short or empty success |
| `no_progress` | Demanded pieces made no new progress for the idle budget / ETIMEDOUT |
| `progressing_slow` | New demanded-piece progress, but absolute budget exhausted / ETIMEDOUT |
| `busy` | Admission/rate/reader-gate budget expired, not swarm evidence / ETIMEDOUT |
| `metadata_pending` | Metadata did not become available within the budget / ETIMEDOUT |
| `not_loaded` | Hash absent/engine closed / ENOENT |
| `file_missing` | Loaded metadata has no such file ID / ENOENT |
| `cancelled` | Caller cancellation or pump seek interruption / EINTR |
| `deadline` | Caller deadline, not a dead-swarm inference / ETIMEDOUT |
| `invalid_range` | Negative, overflowing or beyond-file range / EINVAL |
| `io_error` | Other reader/storage failure / EIO |

`no_progress` is an observation **within this range and budget**, not proof a swarm can
never recover. Do not turn unknown/absent observations into zero peers or a dead candidate.
`forbidden` and `http_error` additionally describe HTTP Stream policy/status errors.
HTTP Stream now returns ServeContent read/write errors to its caller and sends explicit
404/403/416 statuses; it uses the same bounded, verified reader rather than responsive
unverified reads. A timeout after 206 headers cannot change the HTTP status; the response
is truncated and the handler receives the typed error. Long HTTP requests remain bounded
and clients must issue another range; no silent reconnect or encoding splice occurs.

## Authenticated stats extension

`GET /api/library/stats?hash=<40-hex-infohash>` uses the existing authorization
(`X-Gostream-Token`, or existing loopback-only policy without a configured token).
The additive field `last_read_outcome` is the last terminal **FUSE demand**, not a pump
read. It is null if unobserved. Example:

```json
{
  "last_read_outcome": {
    "cause": "progressing_slow",
    "file_id": 2,
    "offset": 3145851,
    "length": 65536,
    "bytes": 32768,
    "observed_at": "2026-01-01T00:00:00Z"
  }
}
```

The field also accompanies typed JSON 404 `error: "torrent_not_found"`, so a just-unloaded
hash can retain its last outcome. A plain route 404 is **not** that response: it means this
contract is unavailable in the image. Other unknown stats stay null. Polling never updates
`observed_at`, wakes torrents, or changes expiry. Compare hash, file ID, requested range,
and observation time to the demand being diagnosed. History is process-local and bounded
at 1024 hashes; absence after eviction/restart is unknown. Concurrent demands publish in
completion order; this is a last-observation API, not a durable per-request event log.

## Reproducible fixtures

The root/native/torr Go tests invoke the real FUSE adapter, native reader, anacrolix
reader, SHA-1 verifier and (separately) production cache-reader wrapper. `internal/testtorrent`
is an offline controllable storage fixture, not a replacement reader or a policy stub.
Its movie and episode contain 8 MiB of deterministic nonzero data; the episode begins
300123 bytes into a multi-file torrent. Pieces are 128 KiB. Tests cache the first MiB,
release verified middle pieces gradually, or leave the middle unavailable. They assert
content, range identity, partial delivery, elapsed bounds, priority, slot/reader/goroutine
release, cancellation at admission/rate/dedup/fetch, shared-pump seeks, and typed telemetry.
The 180–250ms idle / 230–1000ms maximum fixture policies shorten time without replacing
the real data path. No network swarm, FUSE mount, credentials or media downloads are needed.

From the task's beehive checkout:

```sh
beehive submodule worktree exec gostream bee-phantom-midfile-seek-read-contract -- go test -count=1 . ./internal/gostorm/native ./internal/gostorm/torr
beehive submodule worktree exec gostream bee-phantom-midfile-seek-read-contract -- go test -count=1 ./...
beehive submodule worktree exec gostream bee-phantom-midfile-seek-read-contract -- go build -o /var/tmp/agent-scratch/phantom-midfile-seek-read-contract/gostream .
```

Create that output directory before the build. After merge, use the new branch/worktree
name in these invocations. The existing image pipeline and image pinning must publish
and deploy this source before a parent can rely on the API; restarting an older binary
cannot add the contract.
