package ai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"blackwatch/internal/models"
)

type stubParser struct {
	match *models.Match
	err   error
	calls int
}

func (s *stubParser) ParseImage(ctx context.Context, data []byte) (*models.Match, error) {
	return s.ParseImageWithPlayers(ctx, data, nil)
}

func (s *stubParser) ParseImageWithPlayers(ctx context.Context, data []byte, expected []string) (*models.Match, error) {
	s.calls++
	return s.match, s.err
}

func TestOCRClientMultipartParseSuccess(t *testing.T) {
	var gotExpected []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/parse" || r.Method != http.MethodPost {
			http.Error(w, "bad route", http.StatusNotFound)
			return
		}
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if raw := r.FormValue("expected_players"); raw != "" {
			_ = json.Unmarshal([]byte(raw), &gotExpected)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"players": [
				{"player_name": "Hero1", "result": "WIN", "kills": 12, "deaths": 1, "assists": 7, "champion": "Fanny", "hero_confidence": 0.91},
				{"player_name": "Hero2", "result": "LOSE", "kills": 2, "deaths": 8, "assists": 4, "champion": "Layla", "hero_confidence": 0.87}
			],
			"mvp": "Hero1",
			"svp": "Hero2",
			"confidence": 0.92,
			"phash": "0123456789abcdef",
			"warnings": []
		}`))
	}))
	defer srv.Close()

	client := NewOCRClient(srv.URL, 0.65, srv.Client())
	match, err := client.ParseImageWithPlayers(context.Background(), []byte("fake-png-bytes"), []string{"Hero1", "Hero2"})
	if err != nil {
		t.Fatalf("ParseImageWithPlayers failed: %v", err)
	}
	if len(gotExpected) != 2 || gotExpected[0] != "Hero1" {
		t.Fatalf("expected_players not forwarded: %v", gotExpected)
	}
	if len(match.Players) != 2 || match.Players[0].Champion != "Fanny" || match.Players[0].Kills != 12 {
		t.Fatalf("unexpected parsed players: %+v", match.Players)
	}
	if match.MVP != "Hero1" || match.SVP != "Hero2" {
		t.Fatalf("medals = (%q, %q), want (Hero1, Hero2)", match.MVP, match.SVP)
	}
}

func TestOCRClientLowConfidenceTriggersHybridFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"players": [{"player_name": "X", "result": "WIN", "kills": 1, "deaths": 0, "assists": 1, "champion": ""}],
			"confidence": 0.30,
			"warnings": ["kda_mismatch"]
		}`))
	}))
	defer srv.Close()

	ocr := NewOCRClient(srv.URL, 0.65, srv.Client())

	// Standalone OCR returns LowConfidenceError with the partial match attached.
	partial, err := ocr.ParseImage(context.Background(), []byte("img"))
	var lowErr *LowConfidenceError
	if !errors.As(err, &lowErr) {
		t.Fatalf("expected LowConfidenceError, got %v", err)
	}
	if partial == nil || len(partial.Players) != 1 {
		t.Fatalf("expected partial match to be preserved, got %+v", partial)
	}

	// Hybrid with fallback invokes secondary provider on low confidence.
	fb := &stubParser{match: &models.Match{Players: []models.PlayerResult{{PlayerName: "FromFallback", Champion: "Ling"}}}}
	hybrid := NewHybridProvider(ocr, fb, nil)
	got, err := hybrid.ParseImage(context.Background(), []byte("img"))
	if err != nil {
		t.Fatalf("HybridProvider failed: %v", err)
	}
	if fb.calls != 1 || got.Players[0].PlayerName != "FromFallback" {
		t.Fatalf("fallback not used properly: calls=%d got=%+v", fb.calls, got)
	}

	// Local-only mode (no fallback) returns best-effort OCR match instead of failing.
	localOnly := NewHybridProvider(ocr, nil, nil)
	got, err = localOnly.ParseImage(context.Background(), []byte("img"))
	if err != nil || len(got.Players) != 1 {
		t.Fatalf("local-only mode should return best-effort match, got (%+v, %v)", got, err)
	}
}
