package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"time"

	"blackwatch/internal/models"
)

const defaultOCRTimeout = 30 * time.Second

// OCRLogger is the minimal logging interface needed by HybridProvider.
type OCRLogger interface {
	Info(msg string, args ...interface{})
	Warn(msg string, args ...interface{})
}

// OCRClient calls the local OpenCV + RapidOCR + 133-hero portrait HTTP service
// (services/ocr) to parse MLBB scoreboards without external cloud AI calls.
type OCRClient struct {
	baseURL       string
	minConfidence float64
	httpClient    *http.Client
}

type ocrResponse struct {
	Players []struct {
		PlayerName     string  `json:"player_name"`
		Result         string  `json:"result"`
		Kills          int     `json:"kills"`
		Deaths         int     `json:"deaths"`
		Assists        int     `json:"assists"`
		Champion       string  `json:"champion"`
		HeroConfidence float64 `json:"hero_confidence"`
	} `json:"players"`
	MVP        string   `json:"mvp"`
	SVP        string   `json:"svp"`
	Confidence float64  `json:"confidence"`
	PHash      string   `json:"phash"`
	Warnings   []string `json:"warnings"`
}

// LowConfidenceError indicates the OCR service parsed an image but fell below
// the configured confidence threshold, allowing a fallback provider to take over.
type LowConfidenceError struct {
	Confidence float64
	Threshold  float64
	Warnings   []string
	Match      *models.Match
}

func (e *LowConfidenceError) Error() string {
	return fmt.Sprintf("ocr: confidence %.2f below threshold %.2f (warnings: %v)",
		e.Confidence, e.Threshold, e.Warnings)
}

// NewOCRClient constructs an HTTP client for services/ocr.
func NewOCRClient(baseURL string, minConfidence float64, httpClient *http.Client) *OCRClient {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultOCRTimeout}
	}
	return &OCRClient{
		baseURL:       strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		minConfidence: minConfidence,
		httpClient:    httpClient,
	}
}

func (c *OCRClient) ParseImage(ctx context.Context, data []byte) (*models.Match, error) {
	return c.ParseImageWithPlayers(ctx, data, nil)
}

func (c *OCRClient) ParseImageWithPlayers(ctx context.Context, data []byte, expectedPlayers []string) (*models.Match, error) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)

	part, err := mw.CreateFormFile("image", "scoreboard.png")
	if err != nil {
		return nil, fmt.Errorf("ocr: create form file: %w", err)
	}
	if _, err := part.Write(data); err != nil {
		return nil, fmt.Errorf("ocr: write image payload: %w", err)
	}

	if len(expectedPlayers) > 0 {
		encoded, err := json.Marshal(expectedPlayers)
		if err != nil {
			return nil, fmt.Errorf("ocr: encode expected players: %w", err)
		}
		if err := mw.WriteField("expected_players", string(encoded)); err != nil {
			return nil, fmt.Errorf("ocr: write expected_players field: %w", err)
		}
	}

	if err := mw.Close(); err != nil {
		return nil, fmt.Errorf("ocr: close multipart body: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/parse", &body)
	if err != nil {
		return nil, fmt.Errorf("ocr: build request: %w", err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("ocr: request failed: %w", err)
	}
	defer resp.Body.Close()

	rawBody, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("ocr: read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ocr: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(rawBody)))
	}

	var parsed ocrResponse
	if err := json.Unmarshal(rawBody, &parsed); err != nil {
		return nil, fmt.Errorf("ocr: decode response: %w", err)
	}
	if len(parsed.Players) == 0 {
		return nil, fmt.Errorf("ocr: no players recognized (warnings: %v)", parsed.Warnings)
	}

	players := make([]models.PlayerResult, 0, len(parsed.Players))
	for _, p := range parsed.Players {
		players = append(players, models.PlayerResult{
			PlayerName: p.PlayerName,
			Result:     p.Result,
			Kills:      p.Kills,
			Deaths:     p.Deaths,
			Assists:    p.Assists,
			Champion:   p.Champion,
		})
	}

	match := &models.Match{
		Players: players,
		MVP:     parsed.MVP,
		SVP:     parsed.SVP,
	}

	if c.minConfidence > 0 && parsed.Confidence < c.minConfidence {
		return match, &LowConfidenceError{
			Confidence: parsed.Confidence,
			Threshold:  c.minConfidence,
			Warnings:   parsed.Warnings,
			Match:      match,
		}
	}

	return match, nil
}

// ImageParser matches application.AIProvider without importing internal/application.
type ImageParser interface {
	ParseImage(ctx context.Context, data []byte) (*models.Match, error)
	ParseImageWithPlayers(ctx context.Context, data []byte, expectedPlayers []string) (*models.Match, error)
}

// HybridProvider runs local OpenCV+OCR first and falls back to a secondary
// provider (e.g. Gemini) only when local OCR fails or reports low confidence.
type HybridProvider struct {
	primary  ImageParser
	fallback ImageParser
	logger   OCRLogger
}

func NewHybridProvider(primary, fallback ImageParser, logger OCRLogger) *HybridProvider {
	return &HybridProvider{
		primary:  primary,
		fallback: fallback,
		logger:   logger,
	}
}

func (h *HybridProvider) ParseImage(ctx context.Context, data []byte) (*models.Match, error) {
	return h.ParseImageWithPlayers(ctx, data, nil)
}

func (h *HybridProvider) ParseImageWithPlayers(ctx context.Context, data []byte, expectedPlayers []string) (*models.Match, error) {
	match, err := h.primary.ParseImageWithPlayers(ctx, data, expectedPlayers)
	if err == nil {
		return match, nil
	}

	if h.fallback != nil {
		if h.logger != nil {
			h.logger.Warn("ocr: primary parser failed (%v), falling back to secondary provider", err)
		}
		fbMatch, fbErr := h.fallback.ParseImageWithPlayers(ctx, data, expectedPlayers)
		if fbErr == nil {
			return fbMatch, nil
		}
		if h.logger != nil {
			h.logger.Warn("ocr: fallback parser also failed: %v", fbErr)
		}
		return nil, fbErr
	}

	// No fallback configured: if primary returned a parsed match with low
	// confidence, return the best-effort OCR match rather than dropping it.
	if match != nil && len(match.Players) > 0 {
		if h.logger != nil {
			h.logger.Warn("ocr: returning low-confidence result without fallback (%v)", err)
		}
		return match, nil
	}
	return nil, err
}
