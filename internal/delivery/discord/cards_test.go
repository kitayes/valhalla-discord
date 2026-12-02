package discord

import (
	"bytes"
	"image/png"
	"testing"

	"blackwatch/internal/domain"

	"github.com/bwmarrin/discordgo"
)

func TestRenderProfileCardProducesValidPNG(t *testing.T) {
	cases := []struct {
		name string
		data ProfileCardData
	}{
		{
			name: "full obsidian cyrillic passport with sparkline",
			data: ProfileCardData{
				PlayerName:    "Вальхалла_Киберспорт",
				PlayerID:      42,
				MMR:           2280,
				Tier:          domain.TierSS,
				Matches:       34,
				Wins:          23,
				Losses:        11,
				Kills:         240,
				Deaths:        90,
				Assists:       195,
				MVP:           9,
				SVP:           2,
				CurrentStreak: 5,
				BestWinStreak: 7,
				RecentForm:    []bool{true, false, true, true, true, true, true},
				MMRPoints:     []int{1980, 2005, 1990, 2020, 2050, 2085, 2110, 2145, 2190, 2225, 2255, 2280},
				BestDuo:       "Айбек (80% · 8W-2L)",
				Nemesis:       "Тёмный (20% · 1W-4L)",
				HeroSlots: []ProfileHeroSlot{
					{Name: "Fanny", Subtitle: "78% WR · 9 игр"},
					{Name: "Ling", Subtitle: "67% WR · 6 игр"},
					{Name: "Hayabusa", Subtitle: "МЕЙН"},
				},
				Badges:        []string{"Серия 7W", "Мясник", "MVP-машина"},
			},
		},
		{
			name: "minimal unranked player without history",
			data: ProfileCardData{
				PlayerName:    "Newcomer",
				PlayerID:      1,
				MMR:           1000,
				Tier:          domain.TierC,
				CurrentStreak: -3,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := RenderProfileCard(tc.data)
			if err != nil {
				t.Fatalf("RenderProfileCard failed: %v", err)
			}
			img, err := png.Decode(bytes.NewReader(raw))
			if err != nil {
				t.Fatalf("output is not a valid PNG: %v", err)
			}
			if b := img.Bounds(); b.Dx() != 920 || b.Dy() != 540 {
				t.Errorf("PNG size = %dx%d, want 920x540", b.Dx(), b.Dy())
			}
		})
	}
}

func TestRenderMatchResultCardProducesValidPNG(t *testing.T) {
	raw, err := RenderMatchResultCard(MatchCardData{
		MatchID:  77,
		Winner:   domain.TeamA,
		TeamAAvg: 1410,
		TeamBAvg: 1520,
		IsUpset:  true,
		HypeNote: "UPSET! Андердоги переиграли фаворитов с разницей 110 MMR!",
		TeamA: []MatchCardPlayer{
			{Name: "Капитан_А", IsCaptain: true, NewMMR: 1442, Delta: 32, IsMVP: true},
			{Name: "Лесник", NewMMR: 1425, Delta: 27},
			{Name: "Мидер", NewMMR: 1418, Delta: 27},
			{Name: "Голдер", NewMMR: 1390, Delta: 27},
			{Name: "Роумер", NewMMR: 1380, Delta: 27},
		},
		TeamB: []MatchCardPlayer{
			{Name: "Капитан_Б", IsCaptain: true, NewMMR: 1510, Delta: -17, IsSVP: true},
			{Name: "Игрок2", NewMMR: 1495, Delta: -27},
			{Name: "Игрок3", NewMMR: 1480, Delta: -27},
			{Name: "Игрок4", NewMMR: 1520, Delta: -27},
			{Name: "Игрок5", NewMMR: 1490, Delta: -27},
		},
		DateString: "01.12.2026",
	})
	if err != nil {
		t.Fatalf("RenderMatchResultCard failed: %v", err)
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("output is not a valid PNG: %v", err)
	}
	if b := img.Bounds(); b.Dx() != 960 || b.Dy() != 540 {
		t.Errorf("PNG size = %dx%d, want 960x540", b.Dx(), b.Dy())
	}
}

func TestTopHasMMROptionAndDigestRegistered(t *testing.T) {
	byName := commandsByName(t, initBot(t))

	top, ok := byName["top"]
	if !ok {
		t.Fatal("/top not registered")
	}
	foundMMR := false
	for _, opt := range top.Options {
		if opt.Name == "sort" {
			for _, ch := range opt.Choices {
				if ch.Value == "mmr" {
					foundMMR = true
				}
			}
		}
	}
	if !foundMMR {
		t.Error("/top sort option is missing 'mmr' choice")
	}

	if _, ok := byName["digest"]; !ok {
		t.Error("/digest command is not registered")
	}
	heroesCmd, ok := byName["heroes"]
	if !ok {
		t.Fatal("/heroes command is not registered")
	}
	if len(heroesCmd.Options) != 3 {
		t.Fatalf("/heroes has %d options, want 3", len(heroesCmd.Options))
	}
	for _, opt := range heroesCmd.Options {
		if !opt.Autocomplete {
			t.Errorf("/heroes option %q must have Autocomplete=true", opt.Name)
		}
	}
}

func TestHeroCatalogAndPortraits(t *testing.T) {
	if count := HeroCatalogCount(); count < 120 {
		t.Fatalf("HeroCatalogCount = %d, want >= 120 official MLBB heroes", count)
	}
	h, ok := FindHero("yi sun shin")
	if !ok || h.Name != "Yi Sun-shin" {
		t.Fatalf("FindHero('yi sun shin') = (%+v, %v), want Yi Sun-shin", h, ok)
	}
	suggestions := SuggestHeroes("fan", 10)
	if len(suggestions) == 0 || suggestions[0].Name != "Fanny" {
		t.Fatalf("SuggestHeroes('fan') = %+v, want Fanny first", suggestions)
	}
	if img := LoadHeroPortrait("Fanny"); img == nil {
		t.Fatal("LoadHeroPortrait('Fanny') returned nil")
	}
}

func TestRenderLeaderboardCardProducesValidPNG(t *testing.T) {
	raw, err := RenderLeaderboardCard(LeaderboardCardData{
		Title:    "ТОП-10 — РЕЙТИНГ MMR",
		Subtitle: "Всего игроков в рейтинге: 42",
		Rows: []LeaderboardRow{
			{Rank: 1, Name: "Король_Трибуны", Tier: domain.TierSS, MMR: 2310, WinRate: 71, KDA: 5.12, Matches: 28, MVP: 11, Streak: 6},
			{Rank: 2, Name: "ShadowFanny", Tier: domain.TierS, MMR: 1945, WinRate: 64, KDA: 4.30, Matches: 25, MVP: 6, Streak: 3},
			{Rank: 3, Name: "Айбек_Мид", Tier: domain.TierA, MMR: 1620, WinRate: 58, KDA: 3.45, Matches: 22, MVP: 3},
			{Rank: 4, Name: "PlayerFour", Tier: domain.TierB, MMR: 1340, WinRate: 52, KDA: 2.80, Matches: 19, MVP: 1},
			{Rank: 5, Name: "NewStar", Tier: domain.TierC, MMR: 1020, WinRate: 48, KDA: 2.15, Matches: 12},
			{Rank: 6, Name: "ComebackKid", Tier: domain.TierD, MMR: 840, WinRate: 41, KDA: 1.90, Matches: 10},
			{Rank: 7, Name: "TiltMaster", Tier: domain.TierF, MMR: 620, WinRate: 30, KDA: 1.25, Matches: 10},
		},
	})
	if err != nil {
		t.Fatalf("RenderLeaderboardCard failed: %v", err)
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("output is not a valid PNG: %v", err)
	}
	if b := img.Bounds(); b.Dx() != 960 || b.Dy() != 760 {
		t.Errorf("PNG size = %dx%d, want 960x760", b.Dx(), b.Dy())
	}
}

func TestMatchResultButtonsIncludesRoomID(t *testing.T) {
	rows := matchResultButtons(42, false)
	if len(rows) != 1 {
		t.Fatalf("expected 1 button row, got %d", len(rows))
	}
	row := rows[0].(discordgo.ActionsRow)
	if len(row.Components) != 3 {
		t.Fatalf("expected 3 buttons (Team A WIN + Team B WIN + Room ID), got %d", len(row.Components))
	}
	roomBtn := row.Components[2].(discordgo.Button)
	if roomBtn.CustomID != "match_room_btn_42" {
		t.Errorf("third button CustomID = %q, want match_room_btn_42", roomBtn.CustomID)
	}
}
