package discord

import (
	"bytes"
	"image/png"
	"testing"

	"blackwatch/internal/domain"
)

func TestActivityCommandsRegistered(t *testing.T) {
	byName := commandsByName(t, initBot(t))
	for _, name := range []string{"duel", "lfg", "guess", "quests", "shop", "raffle_draw"} {
		if _, ok := byName[name]; !ok {
			t.Errorf("/%s command is not registered", name)
		}
	}
}

func TestHeroQuizRenderingAndMatching(t *testing.T) {
	portrait := LoadHeroPortrait("Fanny")
	if portrait == nil {
		t.Fatal("expected Fanny portrait to load from assets/heroes")
	}

	for _, mode := range []quizMode{quizModeZoom, quizModePixel, quizModeSilhouette} {
		raw, err := RenderHeroQuizImage(portrait, mode)
		if err != nil {
			t.Fatalf("RenderHeroQuizImage(mode=%d) failed: %v", mode, err)
		}
		img, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("mode %d output is not valid PNG: %v", mode, err)
		}
		if b := img.Bounds(); b.Dx() != 280 || b.Dy() != 280 {
			t.Errorf("mode %d size = %dx%d, want 280x280", mode, b.Dx(), b.Dy())
		}
	}

	if !matchesHeroGuess("Fanny", "Fanny") || !matchesHeroGuess("фанни", "Fanny") || !matchesHeroGuess("гусь", "Gusion") || !matchesHeroGuess("и сунь шин", "Yi Sun-shin") {
		t.Error("expected EN and RU hero guesses to match")
	}
	if matchesHeroGuess("Layla", "Fanny") {
		t.Error("Layla must not match Fanny")
	}
}

func TestParseLFGRoleCustomID(t *testing.T) {
	id, role, ok := parseLFGRoleCustomID("lfg_role_14_jungle")
	if !ok || id != 14 || role != domain.RoleJungle {
		t.Fatalf("parseLFGRoleCustomID = (%d, %q, %v)", id, role, ok)
	}
	if _, _, ok := parseLFGRoleCustomID("lfg_role_bad_mid"); ok {
		t.Error("expected malformed custom ID to fail")
	}
}
