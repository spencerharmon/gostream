package dashboard

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"gostream/internal/gostorm/torr"
	"gostream/internal/gostorm/torr/state"
	"gostream/internal/monitor/collector"
)

func TestStatsReadOutcomeContract(t *testing.T) {
	const hash = "1234567890123456789012345678901234567890"
	torr.RecordRead(hash, 2, 3145851, 65536, 123, &torr.ReadError{Cause: "progressing_slow", Err: errOutcomeFixture{}})
	snapshot := torr.LastRead(hash)
	for _, loaded := range []bool{true, false} {
		source := PlayerStatsFunc(func(string) (state.PlayerTorrentStats, collector.StreamStats, bool) {
			return state.PlayerTorrentStats{}, collector.StreamStats{}, loaded
		})
		handler := NewLibraryHandler(LibraryConfig{AuthToken: "secret"}, nil).StatsHandler(source)
		for i := 0; i < 2; i++ {
			req := httptest.NewRequest("GET", "/api/library/stats?hash="+hash, nil)
			req.Header.Set("X-Gostream-Token", "secret")
			rec := httptest.NewRecorder()
			handler(rec, req)
			want := 200
			if !loaded {
				want = 404
			}
			if rec.Code != want {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			var body struct {
				LastRead *torr.ReadObservation `json:"last_read_outcome"`
				Peers    *int                  `json:"peers"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body.LastRead == nil || *body.LastRead != *snapshot || body.Peers != nil {
				t.Fatalf("unknown counters or stale timestamp changed: %+v", body)
			}
		}
		rec := httptest.NewRecorder()
		handler(rec, httptest.NewRequest("GET", "/api/library/stats?hash="+hash, nil))
		if rec.Code != 401 {
			t.Fatalf("observation leaked without auth: %d", rec.Code)
		}
	}
}

type errOutcomeFixture struct{}

func (errOutcomeFixture) Error() string { return "fixture budget exhausted" }
