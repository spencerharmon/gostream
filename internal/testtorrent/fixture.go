// Package testtorrent supplies offline, real-engine fixtures. No swarm, tracker,
// network peer, production file or global engine registry is required.
package testtorrent

import (
	"fmt"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	"gostream/internal/gostorm/torr"
)

const PieceSize = 128 << 10
const FileSize = 8 << 20

type Fixture struct {
	Engine     *torrent.Torrent
	Torrent    *torr.Torrent
	Hash       string
	FileID     int
	FileOffset int64
	Data       []byte
}

func New(t testing.TB, multi bool) *Fixture {
	return NewSized(t, multi, FileSize)
}

// NewSized allows real media sizes beyond the FUSE tail-probe exclusion zone.
func NewSized(t testing.TB, multi bool, size int64) *Fixture {
	t.Helper()
	cfg := torrent.NewDefaultClientConfig()
	cfg.DataDir = t.TempDir()
	cfg.DefaultStorage = memoryStorage{}
	cfg.NoDHT, cfg.DisableTrackers, cfg.NoDefaultPortForwarding = true, true, true
	cfg.DisableTCP, cfg.DisableUTP, cfg.DisableWebtorrent = true, true, true
	client, err := torrent.NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	f := &Fixture{FileID: 1}
	info := metainfo.Info{Name: "movie.mkv", Length: size, PieceLength: PieceSize}
	if multi {
		f.FileID = 2
		f.FileOffset = 300123 // deliberately NOT piece aligned
		info.Name = "season"
		info.Length = 0
		info.Files = []metainfo.FileInfo{{Length: f.FileOffset, Path: []string{"00-extra.bin"}}, {Length: size, Path: []string{"01-episode.mkv"}}}
	}
	f.Data = make([]byte, size+f.FileOffset)
	for i := range f.Data {
		f.Data[i] = byte((i*31 + i/997) % 251)
	}
	for off := 0; off < len(f.Data); off += PieceSize {
		hash := metainfo.HashBytes(f.Data[off:min(off+PieceSize, len(f.Data))])
		info.Pieces = append(info.Pieces, hash[:]...)
	}
	encoded, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	mi := &metainfo.MetaInfo{InfoBytes: encoded}
	f.Engine, err = client.AddTorrent(mi)
	if err != nil {
		t.Fatal(err)
	}
	f.Hash = f.Engine.InfoHash().HexString()
	f.Torrent = &torr.Torrent{Torrent: f.Engine, TorrentSpec: &torrent.TorrentSpec{InfoHash: f.Engine.InfoHash()}}
	// Wait for initial verification of the empty backing files before writing.
	deadline := time.Now().Add(3 * time.Second)
	for {
		checking := false
		for i := 0; i < info.NumPieces(); i++ {
			s := f.Engine.PieceState(i)
			checking = checking || s.Checking || s.Hashing || s.QueuedForHash
		}
		if !checking {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("initial verifier did not finish")
		}
		time.Sleep(time.Millisecond)
	}
	return f
}
func (f *Fixture) Lookup(hash string) *torr.Torrent {
	if hash == f.Hash {
		return f.Torrent
	}
	return nil
}
func (f *Fixture) Piece(i int) error {
	start := i * PieceSize
	end := min(start+PieceSize, len(f.Data))
	n, err := f.Engine.Piece(i).Storage().WriteAt(f.Data[start:end], 0)
	if err != nil {
		return err
	}
	if n != end-start {
		return fmt.Errorf("short fixture write %d", n)
	}
	f.Engine.Piece(i).VerifyData()
	deadline := time.Now().Add(3 * time.Second)
	for !f.Engine.PieceState(i).Complete {
		if time.Now().After(deadline) {
			return fmt.Errorf("piece %d failed verification", i)
		}
		time.Sleep(time.Millisecond)
	}
	return nil
}
func (f *Fixture) Fill(off, length int64) error {
	start := int((f.FileOffset + off) / PieceSize)
	end := int((f.FileOffset + off + length - 1) / PieceSize)
	for i := start; i <= end; i++ {
		if err := f.Piece(i); err != nil {
			return err
		}
	}
	return nil
}
func (f *Fixture) Expected(off int64, n int) []byte {
	return f.Data[f.FileOffset+off : f.FileOffset+off+int64(n)]
}
