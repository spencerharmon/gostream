package torr

import (
	"io"

	"github.com/anacrolix/torrent"
)

// ClientStats returns the BitTorrent client's aggregate connection statistics (dial attempts,
// holepunch outcomes, conn byte/chunk counters), or false when the client is not running.
func ClientStats() (torrent.ClientStats, bool) {
	btsMu.RLock()
	bt := bts
	btsMu.RUnlock()
	if bt == nil {
		return torrent.ClientStats{}, false
	}
	bt.mu.Lock()
	cl := bt.client
	bt.mu.Unlock()
	if cl == nil {
		return torrent.ClientStats{}, false
	}
	return cl.Stats(), true
}

// WriteClientStatus writes the client's full text status (DHT, listeners, per-torrent peers).
func WriteClientStatus(w io.Writer) bool {
	btsMu.RLock()
	bt := bts
	btsMu.RUnlock()
	if bt == nil {
		return false
	}
	bt.mu.Lock()
	cl := bt.client
	bt.mu.Unlock()
	if cl == nil {
		return false
	}
	cl.WriteStatus(w)
	return true
}
