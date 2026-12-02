package application

import (
	"testing"
	"time"

	"blackwatch/internal/models"
)

func TestComputePlayerInsightsStreaksRivalryAndAchievements(t *testing.T) {
	base := time.Date(2026, 11, 1, 18, 0, 0, 0, time.UTC)

	makeMatch := func(id int, offsetH int, wonSelf bool, selfK, selfD, selfA int, hero string, allyID int, allyName string, enemyID int, enemyName string) models.Match {
		selfRes, enemyRes := "WIN", "LOSE"
		if !wonSelf {
			selfRes, enemyRes = "LOSE", "WIN"
		}
		return models.Match{
			ID:        id,
			CreatedAt: base.Add(time.Duration(offsetH) * time.Hour),
			Players: []models.PlayerResult{
				{PlayerID: 1, PlayerName: "Hero", Result: selfRes, Kills: selfK, Deaths: selfD, Assists: selfA, Champion: hero},
				{PlayerID: allyID, PlayerName: allyName, Result: selfRes, Kills: 4, Deaths: 2, Assists: 8},
				{PlayerID: enemyID, PlayerName: enemyName, Result: enemyRes, Kills: 5, Deaths: 5, Assists: 4},
			},
		}
	}

	// 2 losses against Nemesis (ID 30), then 5 wins in a row with BestDuo (ID 20).
	matches := []models.Match{
		makeMatch(1, 1, false, 2, 5, 4, "Fanny", 21, "Other", 30, "Kryptonite"),
		makeMatch(2, 2, false, 3, 6, 5, "Fanny", 21, "Other", 30, "Kryptonite"),
		makeMatch(3, 3, true, 16, 0, 7, "Fanny", 20, "BestMate", 31, "Rival"),
		makeMatch(4, 4, true, 8, 2, 16, "Hayabusa", 20, "BestMate", 31, "Rival"),
		makeMatch(5, 5, true, 9, 1, 8, "Fanny", 20, "BestMate", 32, "OtherEnemy"),
		makeMatch(6, 6, true, 7, 2, 6, "Hayabusa", 20, "BestMate", 32, "OtherEnemy"),
		makeMatch(7, 7, true, 10, 1, 5, "Ling", 20, "BestMate", 31, "Rival"),
	}

	ins := ComputePlayerInsights(matches, 1, models.Medals{MVP: 4, SVP: 3})

	if ins.CurrentStreak != 5 || ins.BestWinStreak != 5 {
		t.Fatalf("streaks = (cur=%d, best=%d), want (5, 5)", ins.CurrentStreak, ins.BestWinStreak)
	}
	if !ins.OnFire() || !ins.BountyTarget() {
		t.Error("expected 5W streak to be both OnFire and BountyTarget")
	}
	if len(ins.RecentForm) != 7 || ins.RecentForm[0] != false || ins.RecentForm[6] != true {
		t.Fatalf("unexpected RecentForm: %v", ins.RecentForm)
	}
	if ins.BestDuo == nil || ins.BestDuo.PlayerID != 20 || ins.BestDuo.Wins != 5 {
		t.Fatalf("BestDuo = %+v, want BestMate (5 wins)", ins.BestDuo)
	}
	if ins.Nemesis == nil || ins.Nemesis.PlayerID != 30 || ins.Nemesis.Losses != 2 {
		t.Fatalf("Nemesis = %+v, want Kryptonite (2 losses)", ins.Nemesis)
	}
	if len(ins.TopHeroes) != 3 || ins.TopHeroes[0].Name != "Fanny" || ins.TopHeroes[0].Matches != 4 {
		t.Fatalf("TopHeroes = %+v, want Fanny (4 matches) first", ins.TopHeroes)
	}
	if len(ins.Achievements) < 5 {
		t.Fatalf("expected >=5 achievements (streak, immortal, butcher, assist god, mvp, svp), got %v", ins.Achievements)
	}
}

func TestComputeBatchStreaks(t *testing.T) {
	base := time.Date(2026, 11, 1, 18, 0, 0, 0, time.UTC)
	matches := []models.Match{
		{ID: 2, CreatedAt: base.Add(2 * time.Hour), Players: []models.PlayerResult{
			{PlayerID: 1, Result: "WIN"}, {PlayerID: 2, Result: "LOSE"},
		}},
		{ID: 1, CreatedAt: base.Add(1 * time.Hour), Players: []models.PlayerResult{
			{PlayerID: 1, Result: "WIN"}, {PlayerID: 2, Result: "LOSE"},
		}},
		{ID: 3, CreatedAt: base.Add(3 * time.Hour), Players: []models.PlayerResult{
			{PlayerID: 1, Result: "WIN"}, {PlayerID: 2, Result: "LOSE"},
		}},
	}
	streaks := ComputeBatchStreaks(matches)
	if streaks[1] != 3 {
		t.Errorf("player 1 streak = %d, want 3", streaks[1])
	}
	if streaks[2] != -3 {
		t.Errorf("player 2 streak = %d, want -3", streaks[2])
	}
}

func TestComputeWeeklyDigest(t *testing.T) {
	base := time.Date(2026, 11, 25, 18, 0, 0, 0, time.UTC)
	matches := []models.Match{
		{ID: 1, CreatedAt: base, Players: []models.PlayerResult{
			{PlayerID: 1, PlayerName: "Carry", Result: "WIN", Kills: 14, Deaths: 1, Assists: 9, Champion: "Fanny"},
			{PlayerID: 2, PlayerName: "Tilted", Result: "LOSE", Kills: 1, Deaths: 8, Assists: 2, Champion: "Layla"},
		}},
		{ID: 2, CreatedAt: base.Add(time.Hour), Players: []models.PlayerResult{
			{PlayerID: 1, PlayerName: "Carry", Result: "WIN", Kills: 10, Deaths: 2, Assists: 6, Champion: "Fanny"},
			{PlayerID: 2, PlayerName: "Tilted", Result: "LOSE", Kills: 2, Deaths: 7, Assists: 3, Champion: "Miya"},
		}},
		{ID: 3, CreatedAt: base.Add(2 * time.Hour), Players: []models.PlayerResult{
			{PlayerID: 1, PlayerName: "Carry", Result: "WIN", Kills: 11, Deaths: 1, Assists: 5, Champion: "Fanny"},
			{PlayerID: 2, PlayerName: "Tilted", Result: "LOSE", Kills: 0, Deaths: 9, Assists: 1, Champion: "Layla"},
		}},
	}

	d := ComputeWeeklyDigest(matches, map[int]models.Medals{1: {MVP: 3}}, 7)
	if d.TotalMatches != 3 || d.UniquePlayers != 2 {
		t.Fatalf("totals = (%d, %d), want (3, 2)", d.TotalMatches, d.UniquePlayers)
	}
	if d.PlayerOfWeek == nil || d.PlayerOfWeek.Name != "Carry" {
		t.Fatalf("PlayerOfWeek = %+v, want Carry", d.PlayerOfWeek)
	}
	if d.MVPMachine == nil || d.MVPMachine.Name != "Carry" {
		t.Fatalf("MVPMachine = %+v, want Carry", d.MVPMachine)
	}
	if d.TiltOfWeek == nil || d.TiltOfWeek.Name != "Tilted" {
		t.Fatalf("TiltOfWeek = %+v, want Tilted", d.TiltOfWeek)
	}
	if d.TopHero == nil || d.TopHero.Name != "Fanny" || d.TopHero.Matches != 3 {
		t.Fatalf("TopHero = %+v, want Fanny (3)", d.TopHero)
	}
	if d.BestSingleGame == nil || d.BestSingleGame.Name != "Carry" {
		t.Fatalf("BestSingleGame = %+v, want Carry", d.BestSingleGame)
	}
}
