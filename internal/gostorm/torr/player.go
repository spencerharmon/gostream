package torr

import (
	"encoding/hex"

	"github.com/anacrolix/torrent/metainfo"
	"gostream/internal/gostorm/torr/state"
)

// PlayerStats looks up a loaded torrent without waking it, reading the database,
// extending its expiry, or enumerating peers/files/pieces. Polling is O(1).
// Persisted but unloaded torrents are not live engine state and return false.
func PlayerStats(hashHex string) (state.PlayerTorrentStats, bool) {
	var hash metainfo.Hash
	data, err := hex.DecodeString(hashHex)
	if err != nil || len(data) != len(hash) {
		return state.PlayerTorrentStats{}, false
	}
	copy(hash[:], data)
	btsMu.RLock()
	defer btsMu.RUnlock()
	if bts == nil {
		return state.PlayerTorrentStats{}, false
	}
	t := bts.GetTorrent(hash)
	if t == nil {
		return state.PlayerTorrentStats{}, false
	}
	if sample := t.playerStats.Load(); sample != nil {
		return *sample, true
	}
	return state.PlayerTorrentStats{}, true
}

// CompletedFileRunFrom returns the exclusive file offset up to which file fileID
// (1-based, as FUSE handles store it) is contiguously downloaded starting at off,
// i.e. data a player can read without any peer. Returns off when the piece at off
// is incomplete or the torrent is not loaded. Bounded by the file's piece count.
func CompletedFileRunFrom(hashHex string, fileID int, off int64) int64 {
	var hash metainfo.Hash
	data, err := hex.DecodeString(hashHex)
	if err != nil || len(data) != len(hash) {
		return off
	}
	copy(hash[:], data)
	btsMu.RLock()
	defer btsMu.RUnlock()
	if bts == nil {
		return off
	}
	t := bts.GetTorrent(hash)
	if t == nil || t.Torrent == nil || t.Torrent.Info() == nil {
		return off
	}
	files := t.Torrent.Files()
	if fileID < 1 || fileID > len(files) {
		return off
	}
	f := files[fileID-1]
	pieceLen := t.Torrent.Info().PieceLength
	if pieceLen <= 0 || off < 0 || off >= f.Length() {
		return off
	}
	fileEnd := f.Offset() + f.Length()
	pos := f.Offset() + off
	for pos < fileEnd {
		piece := int(pos / pieceLen)
		if !t.Torrent.PieceState(piece).Complete {
			break
		}
		pos = int64(piece+1) * pieceLen
	}
	return min(pos, fileEnd) - f.Offset()
}
