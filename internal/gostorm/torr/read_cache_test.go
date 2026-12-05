package torr

import (
	"context"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	"gostream/internal/gostorm/settings"
	"gostream/internal/gostorm/torr/storage/torrstor"
)

// Exercise the production cache-reader wrapper too, not only disk-backed or
// custom-storage anacrolix readers. Cancellation must remove readers and slots.
func TestReadRangeClosesCacheReader(t *testing.T) {
	old := settings.BTsets
	settings.BTsets = &settings.BTSets{}
	defer func() { settings.BTsets = old }()
	cfg := torrent.NewDefaultClientConfig()
	cfg.DataDir = t.TempDir()
	cfg.NoDHT, cfg.DisableTrackers, cfg.NoDefaultPortForwarding = true, true, true
	cfg.DisableTCP, cfg.DisableUTP, cfg.DisableWebtorrent = true, true, true
	client, err := torrent.NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	info := metainfo.Info{Name: "movie.mkv", Length: 65536, PieceLength: 65536, Pieces: make([]byte, 20)}
	encoded, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	engine, err := client.AddTorrent(&metainfo.MetaInfo{InfoBytes: encoded})
	if err != nil {
		t.Fatal(err)
	}
	cache := torrstor.NewCache(1<<20, nil)
	cache.Init(&info, engine.InfoHash())
	cache.SetTorrent(engine)
	defer cache.Close()
	tor := &Torrent{Torrent: engine, cache: cache}
	for i := 0; i < 10; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		n, err := tor.ReadRange(ctx, 1, 32768, make([]byte, 4096), DefaultReadPolicy())
		cancel()
		if n != 0 || ReadCause(err) != "deadline" {
			t.Fatalf("%d %v", n, err)
		}
		if cache.Readers() != 0 || cache.GetUseReaders() != 0 {
			t.Fatalf("leaked readers=%d active=%d", cache.Readers(), cache.GetUseReaders())
		}
	}
	if priority := engine.PieceState(0).Priority; priority != 0 {
		t.Fatalf("leaked reader priority %v", priority)
	}
}
