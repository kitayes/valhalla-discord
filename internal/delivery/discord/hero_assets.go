package discord

import (
	"encoding/json"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"

	_ "golang.org/x/image/webp"
)

// HeroAsset describes one MLBB hero entry from assets/heroes/heroes.json.
type HeroAsset struct {
	ID    int      `json:"id"`
	Name  string   `json:"name"`
	File  string   `json:"file"`
	Roles []string `json:"roles,omitempty"`
}

var (
	heroCatalogOnce sync.Once
	heroDirResolved string
	heroList        []HeroAsset
	heroByNorm      map[string]HeroAsset

	portraitCacheMu sync.RWMutex
	portraitCache   = make(map[string]image.Image)
)

func normalizeHeroKey(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var sb strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

func resolveHeroesDir() string {
	candidates := []string{
		filepath.Join("assets", "heroes"),
		filepath.Join("..", "assets", "heroes"),
		filepath.Join("..", "..", "assets", "heroes"),
		filepath.Join("..", "..", "..", "assets", "heroes"),
	}
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && info.IsDir() {
			return c
		}
	}
	return filepath.Join("assets", "heroes")
}

func loadHeroCatalog() {
	heroCatalogOnce.Do(func() {
		heroDirResolved = resolveHeroesDir()
		heroByNorm = make(map[string]HeroAsset, 140)

		manifestPath := filepath.Join(heroDirResolved, "heroes.json")
		raw, err := os.ReadFile(manifestPath)
		if err == nil {
			var parsed []HeroAsset
			if jsonErr := json.Unmarshal(raw, &parsed); jsonErr == nil && len(parsed) > 0 {
				heroList = parsed
				for _, h := range parsed {
					heroByNorm[normalizeHeroKey(h.Name)] = h
				}
				return
			}
		}

		// Fallback: scan directory directly if heroes.json is absent.
		entries, err := os.ReadDir(heroDirResolved)
		if err != nil {
			return
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			ext := strings.ToLower(filepath.Ext(e.Name()))
			if ext != ".png" && ext != ".webp" && ext != ".jpg" && ext != ".jpeg" {
				continue
			}
			name := strings.TrimSuffix(e.Name(), filepath.Ext(e.Name()))
			h := HeroAsset{Name: name, File: e.Name()}
			heroList = append(heroList, h)
			heroByNorm[normalizeHeroKey(name)] = h
		}
	})
}

// FindHero resolves a hero name (case- and punctuation-insensitive) against the
// official assets/heroes catalog.
func FindHero(name string) (HeroAsset, bool) {
	loadHeroCatalog()
	h, ok := heroByNorm[normalizeHeroKey(name)]
	return h, ok
}

// HeroCatalogCount reports how many MLBB heroes are loaded in assets/heroes.
func HeroCatalogCount() int {
	loadHeroCatalog()
	return len(heroList)
}

// SuggestHeroes returns up to limit heroes matching prefix (prefix matches first,
// then substring matches). Used for Discord autocomplete in /heroes.
func SuggestHeroes(prefix string, limit int) []HeroAsset {
	loadHeroCatalog()
	if limit <= 0 {
		return nil
	}
	q := normalizeHeroKey(prefix)
	if q == "" {
		if len(heroList) <= limit {
			out := make([]HeroAsset, len(heroList))
			copy(out, heroList)
			return out
		}
		out := make([]HeroAsset, limit)
		copy(out, heroList[:limit])
		return out
	}

	var prefixMatches, subMatches []HeroAsset
	for _, h := range heroList {
		key := normalizeHeroKey(h.Name)
		if strings.HasPrefix(key, q) {
			prefixMatches = append(prefixMatches, h)
		} else if strings.Contains(key, q) {
			subMatches = append(subMatches, h)
		}
	}

	out := make([]HeroAsset, 0, limit)
	for _, h := range prefixMatches {
		out = append(out, h)
		if len(out) >= limit {
			return out
		}
	}
	for _, h := range subMatches {
		out = append(out, h)
		if len(out) >= limit {
			return out
		}
	}
	return out
}

// LoadHeroPortrait loads and caches the portrait image for heroName, or returns
// nil when no matching portrait exists on disk.
func LoadHeroPortrait(heroName string) image.Image {
	h, ok := FindHero(heroName)
	if !ok || h.File == "" {
		return nil
	}
	key := normalizeHeroKey(h.Name)

	portraitCacheMu.RLock()
	if cached, found := portraitCache[key]; found {
		portraitCacheMu.RUnlock()
		return cached
	}
	portraitCacheMu.RUnlock()

	f, err := os.Open(filepath.Join(heroDirResolved, h.File))
	if err != nil {
		return nil
	}
	defer f.Close()

	img, _, err := image.Decode(f)
	if err != nil {
		return nil
	}

	portraitCacheMu.Lock()
	portraitCache[key] = img
	portraitCacheMu.Unlock()
	return img
}
