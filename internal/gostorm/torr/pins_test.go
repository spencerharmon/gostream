package torr

import (
	"testing"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
)

func TestSetPinsReplacesSetAndSkipsInvalid(t *testing.T) {
	a := "08079CB5F524683E3A8DA9E31F53AB81663B2501"
	b := "873524275eba3560ab402440bd1382b1abaeda18"
	if n, bad := SetPins([]string{a, b, "nothex", ""}); n != 2 || bad != 2 {
		t.Fatalf("got pinned=%d invalid=%d, want 2/2", n, bad)
	}
	var ha metainfo.Hash
	_ = ha.FromHexString("08079cb5f524683e3a8da9e31f53ab81663b2501")
	if !IsPinned(ha) {
		t.Fatal("upper-case input must pin the hash")
	}
	if n, _ := SetPins([]string{b}); n != 1 || IsPinned(ha) {
		t.Fatal("SetPins must replace, not merge")
	}
	SetPins(nil)
}

// A pinned torrent with no readers and an elapsed idle timer must not expire; unpinned must.
func TestPinnedTorrentNeverExpires(t *testing.T) {
	var h metainfo.Hash
	_ = h.FromHexString("873524275eba3560ab402440bd1382b1abaeda18")
	tor := &Torrent{TorrentSpec: &torrent.TorrentSpec{InfoHash: h}}
	tor.expiredTime = time.Now().Add(-time.Hour)
	if !tor.expired() {
		t.Fatal("precondition: an idle unpinned torrent expires")
	}
	SetPins([]string{h.HexString()})
	defer SetPins(nil)
	if tor.expired() {
		t.Fatal("a pinned torrent must never idle out")
	}
}
