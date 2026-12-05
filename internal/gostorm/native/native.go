package native

import (
	"fmt"

	"gostream/internal/gostorm/torr"
	"gostream/internal/gostorm/torr/state"
	apiUtils "gostream/internal/gostorm/web/api/utils"
	"gostream/internal/warmup"
	"log"
	"sync"
	"time"
)

// TorrentStats is used by NativeClient methods to report torrent status.
type TorrentStats struct {
	Hash          string  `json:"hash"`
	Title         string  `json:"title"`
	DownloadSpeed float64 `json:"download_speed"`
	TotalPeers    int     `json:"total_peers"`
	ActivePeers   int     `json:"active_peers"`
	Downloaded    int64   `json:"downloaded"`
}

// NativeClient abstracts direct calls to the internal GoStorm instance
// eliminating HTTP overhead for metadata operations.
type NativeClient struct {
	lookup func(string) *torr.Torrent
	policy torr.ReadPolicy
	// Stateless client
	activeHashes  sync.Map      // Map[string]bool - Fast lookup for active torrents
	wakeSemaphore chan struct{} // V239: Limit concurrent Wake calls (max 10)
}

// NewNativeClient creates a new native bridge client
func NewNativeClient() *NativeClient {
	return &NativeClient{
		wakeSemaphore: make(chan struct{}, 25), // Max 25 concurrent Wake operations
	}
}

// Wake triggers the start of a torrent (Ghost -> Active) entirely in-memory
// Synchronous & Deduplicated.
func (c *NativeClient) Wake(magnetUrl string, fileIdx int) error {
	// V239-Semaphore: Guard against "Thread Exhaustion" during massive scans
	select {
	case c.wakeSemaphore <- struct{}{}:
		defer func() { <-c.wakeSemaphore }()
	default:
		// Fail-Fast: If >10 Opens are pending, we drop the request to save the filesystem.
		// Player will retry, or fail this specific file, but FUSE remains alive.
		return fmt.Errorf("wake semaphore exhausted (system busy)")
	}
	// 1. Parse Magnet/Link to get hash
	spec, err := apiUtils.ParseLink(magnetUrl)
	if err != nil {
		return fmt.Errorf("parse link error: %w", err)
	}
	hash := spec.InfoHash.HexString()

	// 2. Dedup: Check if already active (optimization)
	var t *torr.Torrent
	if _, ok := c.activeHashes.Load(hash); ok {
		// V255: Use PeekTorrent to check RAM only, not re-activate from DB.
		if existing := torr.PeekTorrent(hash); existing != nil && existing.Torrent != nil {
			t = existing
			// V265: If we have an existing torrent, we fall through to the metadata check
			// instead of returning nil, to ensure Open waits if metadata isn't ready.
		} else {
			// If not in core but in our map, remove it and proceed to add
			c.activeHashes.Delete(hash)
		}
	}

	// 3. Synchronous Wakeup
	if t == nil {
		// Add/Start Torrent via Internal API
		var err error
		t, err = torr.AddTorrent(spec, "", "", "", "")
		if err != nil {
			return fmt.Errorf("add torrent error: %w", err)
		}
	}

	// Wait for metadata
	if t != nil {
		if t.Torrent != nil && t.Torrent.Info() == nil {
			// Metadata NOT ready yet - wait with 45s timeout (Resilience)
			timer := time.NewTimer(45 * time.Second)
			defer timer.Stop()

			select {
			case <-t.Torrent.GotInfo():
				// Metadata ready — fall through to log below
			case <-timer.C:
				log.Printf("[NativeBridge] Metadata timeout for %s", hash)
				return fmt.Errorf("torrent metadata timeout (45s): %s", hash)
			}
		}
		pieceLenKB := 0
		if t.Torrent != nil {
			if info := t.Torrent.Info(); info != nil {
				pieceLenKB = int(info.PieceLength) / 1024
			}
		}
		log.Printf("[NativeBridge] Metadata ready for %s (piece=%dKB)", hash, pieceLenKB)
		// V255: Save metadata to DB immediately so next Wake() skips GotInfo() wait.
		// Note: ForceSaveTorrentToDB at torrent expiry captures the full peer swarm
		// safely (no streaming active). The previous 90s delayed goroutine was
		// removed (V306) because it fired during active playback, causing cl._mu
		// contention (PeerConns snapshot) that briefly stalled the pump.
		torr.SaveTorrentToDB(t)

		// Optimistic active update
		c.activeHashes.Store(hash, true)
	}

	return nil
}

// CleanupHashes removes hashes from the local map that are no longer present in the GoStorm core.
// Prevents memory leaks in long-running sessions.
func (c *NativeClient) CleanupHashes() int {
	removed := 0
	c.activeHashes.Range(func(key, value interface{}) bool {
		hash := key.(string)
		// V255: Use PeekTorrent to avoid re-activating expired torrents from DB.
		// GetTorrent() would re-activate DB-only entries, causing infinite loops.
		// Check Torrent handle (nil = DB-only or not found, non-nil = active in engine).
		t := torr.PeekTorrent(hash)
		if t == nil || t.Torrent == nil {
			c.activeHashes.Delete(hash)
			removed++
		}
		return true
	})
	return removed
}

// ListTorrents returns all torrents
func (c *NativeClient) ListTorrents() ([]TorrentStats, error) {
	list := torr.ListTorrent()
	result := make([]TorrentStats, 0, len(list))

	for _, t := range list {
		if t != nil {
			result = append(result, *convertStatusToStats(t.Status()))
		}
	}
	return result, nil
}

// RemoveTorrent removes a torrent from the server
func (c *NativeClient) RemoveTorrent(hash string) error {
	torr.RemTorrent(hash)
	// V272: Clean up disk warmup files for this hash
	if warmup.DiskWarmup != nil && hash != "" {
		warmup.DiskWarmup.RemoveHash(hash)
	}
	return nil
}

// convertStatusToStats maps internal TorrentStatus to our local TorrentStats struct
func convertStatusToStats(st *state.TorrentStatus) *TorrentStats {
	if st == nil {
		return nil
	}

	return &TorrentStats{
		Hash:          st.Hash,
		Title:         st.Title,
		DownloadSpeed: st.DownloadSpeed,
		TotalPeers:    st.TotalPeers,
		ActivePeers:   st.ActivePeers,
		Downloaded:    st.LoadedSize,
	}
}
