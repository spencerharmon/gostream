package main

import (
	"encoding/json"
	"net/http"

	"gostream/internal/gostorm/torr"
)

type pinsRequest struct {
	InfoHashes []string `json:"info_hashes"`
}

type pinsResponse struct {
	Pinned  int `json:"pinned"`
	Invalid int `json:"invalid,omitempty"`
}

// pinsHandler serves /api/library/pins. POST replaces the pinned set (phantom-library pushes
// its materialised / favourited / in-progress items); GET returns the current count. Pinned
// torrents never idle out and are kept loaded by the pin keeper.
func pinsHandler(authorize func(http.ResponseWriter, *http.Request) bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !authorize(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(pinsResponse{Pinned: len(torr.PinnedHashes())})
		case http.MethodPost:
			var req pinsRequest
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_json"})
				return
			}
			pinned, invalid := torr.SetPins(req.InfoHashes)
			_ = json.NewEncoder(w).Encode(pinsResponse{Pinned: pinned, Invalid: invalid})
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}
}
