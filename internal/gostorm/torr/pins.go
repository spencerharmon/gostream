package torr

import (
	"strings"
	"sync"
	"time"

	"github.com/anacrolix/torrent/metainfo"

	"gostream/internal/gostorm/log"
)

// Pinned torrents are the ones users care about most (materialised, favourited, in-progress
// items; the set is pushed by phantom-library). A pinned torrent never idles out: it stays
// loaded, keeps its peer connections, keeps announcing on the DHT, and so can accept seeders
// behind NAT that only find us minutes later. Unpinned torrents still close after
// TorrentDisconnectTimeout. The pin keeper reloads any pinned torrent that is not loaded.

const (
	pinKeeperInterval = time.Minute
	// Wakes per keeper tick, so a large pin set reloads gradually instead of in one burst.
	pinWakesPerTick = 20
)

var (
	pinsMu sync.RWMutex
	pins   = map[metainfo.Hash]struct{}{}
)

// SetPins replaces the pinned set. Invalid hashes are skipped and counted.
func SetPins(hexHashes []string) (pinned, invalid int) {
	next := make(map[metainfo.Hash]struct{}, len(hexHashes))
	for _, h := range hexHashes {
		h = strings.ToLower(strings.TrimSpace(h))
		if len(h) != 40 {
			invalid++
			continue
		}
		var mh metainfo.Hash
		if err := mh.FromHexString(h); err != nil {
			invalid++
			continue
		}
		next[mh] = struct{}{}
	}
	pinsMu.Lock()
	pins = next
	pinsMu.Unlock()
	return len(next), invalid
}

// IsPinned reports whether the torrent is pinned.
func IsPinned(h metainfo.Hash) bool {
	pinsMu.RLock()
	_, ok := pins[h]
	pinsMu.RUnlock()
	return ok
}

// PinnedHashes returns a snapshot of the pinned set.
func PinnedHashes() []metainfo.Hash {
	pinsMu.RLock()
	defer pinsMu.RUnlock()
	out := make([]metainfo.Hash, 0, len(pins))
	for h := range pins {
		out = append(out, h)
	}
	return out
}

// keepPinned reloads up to pinWakesPerTick pinned torrents that are not loaded and returns
// how many it woke and how many pinned torrents are loaded.
func (bt *BTServer) keepPinned() (woken, loaded int) {
	for _, h := range PinnedHashes() {
		if bt.GetTorrent(h) != nil {
			loaded++
			continue
		}
		if woken >= pinWakesPerTick {
			continue
		}
		if GetTorrent(h.HexString()) != nil {
			woken++
		}
	}
	return woken, loaded
}

func (bt *BTServer) logPinKeeper(woken, loaded int) {
	if woken > 0 {
		log.TLogln("[PinKeeper] woke", woken, "pinned torrents;", loaded, "already loaded of", len(PinnedHashes()))
	}
}
