package application

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"blackwatch/internal/models"
)

const (
	onFireStreakThreshold = 3
	bountyStreakThreshold = 5
	minPairGames          = 2
	recentFormLimit       = 8
	topHeroesLimit        = 3
)

// PairStat summarizes a player's record alongside a teammate or against an opponent.
type PairStat struct {
	PlayerID int
	Name     string
	Matches  int
	Wins     int
	Losses   int
}

func (p PairStat) WinRate() float64 {
	if p.Matches == 0 {
		return 0
	}
	return float64(p.Wins) * 100 / float64(p.Matches)
}

// HeroStat summarizes a player's performance on one hero.
type HeroStat struct {
	Name    string
	Matches int
	Wins    int
	Kills   int
	Deaths  int
	Assists int
}

func (h HeroStat) WinRate() float64 {
	if h.Matches == 0 {
		return 0
	}
	return float64(h.Wins) * 100 / float64(h.Matches)
}

func (h HeroStat) KDA() float64 {
	if h.Deaths == 0 {
		return float64(h.Kills + h.Assists)
	}
	return float64(h.Kills+h.Assists) / float64(h.Deaths)
}

// PlayerInsights holds the narrative/hype layer computed from a player's season matches.
type PlayerInsights struct {
	CurrentStreak int // >0 win streak, <0 loss streak
	BestWinStreak int
	RecentForm    []bool // chronological (oldest -> newest), up to recentFormLimit
	BestDuo       *PairStat
	Nemesis       *PairStat
	TopHeroes     []HeroStat
	Achievements  []string
}

// OnFire reports whether the player is riding a 3+ win streak.
func (i *PlayerInsights) OnFire() bool {
	return i != nil && i.CurrentStreak >= onFireStreakThreshold
}

// BountyTarget reports whether the player has a 5+ win streak worthy of a bounty callout.
func (i *PlayerInsights) BountyTarget() bool {
	return i != nil && i.CurrentStreak >= bountyStreakThreshold
}

// DigestHighlight describes one featured player/moment in the weekly digest.
type DigestHighlight struct {
	PlayerID int
	Name     string
	Summary  string
}

// WeeklyDigest aggregates the past 7 days of mix activity for a community recap.
type WeeklyDigest struct {
	PeriodDays     int
	TotalMatches   int
	UniquePlayers  int
	PlayerOfWeek   *DigestHighlight
	MVPMachine     *DigestHighlight
	BestSingleGame *DigestHighlight
	TiltOfWeek     *DigestHighlight
	TopHero        *HeroStat
}

// GetPlayerInsights computes streaks, recent form, duo/nemesis rivalries, top
// heroes, and achievements for playerID over the active season.
func (s *MatchServiceImpl) GetPlayerInsights(ctx context.Context, playerID int) (*PlayerInsights, error) {
	seasonStart, err := s.repo.GetSeasonStartDate(ctx)
	if err != nil {
		return nil, fmt.Errorf("insights: failed to get season start: %w", err)
	}
	matches, err := s.repo.GetAllAfter(ctx, seasonStart)
	if err != nil {
		return nil, fmt.Errorf("insights: failed to get matches: %w", err)
	}
	medalsMap, err := s.repo.GetMedalCountsAfter(ctx, seasonStart)
	if err != nil {
		s.logger.Warn("insights: failed to get season medals: %v", err)
		medalsMap = map[int]models.Medals{}
	}
	return ComputePlayerInsights(matches, playerID, medalsMap[playerID]), nil
}

// GetBatchStreaks returns the current streak (>0 wins, <0 losses) for every
// player who has played this season.
func (s *MatchServiceImpl) GetBatchStreaks(ctx context.Context) (map[int]int, error) {
	seasonStart, err := s.repo.GetSeasonStartDate(ctx)
	if err != nil {
		return nil, fmt.Errorf("streaks: failed to get season start: %w", err)
	}
	matches, err := s.repo.GetAllAfter(ctx, seasonStart)
	if err != nil {
		return nil, fmt.Errorf("streaks: failed to get matches: %w", err)
	}
	return ComputeBatchStreaks(matches), nil
}

// GetWeeklyDigest computes a 7-day community recap from recent matches and medals.
func (s *MatchServiceImpl) GetWeeklyDigest(ctx context.Context) (*WeeklyDigest, error) {
	now := time.Now()
	since := now.AddDate(0, 0, -7)
	matches, err := s.repo.GetAllAfter(ctx, since)
	if err != nil {
		return nil, fmt.Errorf("digest: failed to get recent matches: %w", err)
	}
	medals, err := s.repo.GetMedalCountsAfter(ctx, since)
	if err != nil {
		s.logger.Warn("digest: failed to get recent medals: %v", err)
		medals = map[int]models.Medals{}
	}
	return ComputeWeeklyDigest(matches, medals, 7), nil
}

// ComputePlayerInsights is pure and deterministic so unit tests can exercise
// every streak, rivalry, hero, and badge edge case directly.
func ComputePlayerInsights(matches []models.Match, playerID int, medals models.Medals) *PlayerInsights {
	ordered := sortMatchesChronological(matches)

	ins := &PlayerInsights{}
	teammates := make(map[int]*PairStat)
	opponents := make(map[int]*PairStat)
	heroes := make(map[string]*HeroStat)

	var (
		totalMatches int
		runWin       int
		hadImmortal  bool
		hadButcher   bool
		hadAssistGod bool
	)

	for _, m := range ordered {
		var self *models.PlayerResult
		for idx := range m.Players {
			if m.Players[idx].PlayerID == playerID {
				self = &m.Players[idx]
				break
			}
		}
		if self == nil {
			continue
		}

		totalMatches++
		won := strings.EqualFold(self.Result, "WIN")
		ins.RecentForm = append(ins.RecentForm, won)

		if won {
			if ins.CurrentStreak >= 0 {
				ins.CurrentStreak++
			} else {
				ins.CurrentStreak = 1
			}
			runWin++
			if runWin > ins.BestWinStreak {
				ins.BestWinStreak = runWin
			}
			if self.Deaths == 0 {
				hadImmortal = true
			}
		} else {
			if ins.CurrentStreak <= 0 {
				ins.CurrentStreak--
			} else {
				ins.CurrentStreak = -1
			}
			runWin = 0
		}

		if self.Kills >= 15 {
			hadButcher = true
		}
		if self.Assists >= 15 {
			hadAssistGod = true
		}

		if champ := strings.TrimSpace(self.Champion); champ != "" && !strings.EqualFold(champ, "unknown") {
			key := strings.ToLower(champ)
			hs, ok := heroes[key]
			if !ok {
				hs = &HeroStat{Name: champ}
				heroes[key] = hs
			}
			hs.Matches++
			if won {
				hs.Wins++
			}
			hs.Kills += self.Kills
			hs.Deaths += self.Deaths
			hs.Assists += self.Assists
		}

		for _, other := range m.Players {
			if other.PlayerID == playerID || other.PlayerID == 0 {
				continue
			}
			sameSide := strings.EqualFold(other.Result, self.Result)
			bucket := opponents
			if sameSide {
				bucket = teammates
			}
			ps, ok := bucket[other.PlayerID]
			if !ok {
				ps = &PairStat{PlayerID: other.PlayerID, Name: other.PlayerName}
				bucket[other.PlayerID] = ps
			}
			if other.PlayerName != "" {
				ps.Name = other.PlayerName
			}
			ps.Matches++
			if won {
				ps.Wins++
			} else {
				ps.Losses++
			}
		}
	}

	if len(ins.RecentForm) > recentFormLimit {
		ins.RecentForm = ins.RecentForm[len(ins.RecentForm)-recentFormLimit:]
	}

	// Best duo: highest winrate among teammates with >= minPairGames (must have at least 1 win).
	for _, ps := range teammates {
		if ps.Matches < minPairGames || ps.Wins == 0 {
			continue
		}
		if ins.BestDuo == nil ||
			ps.WinRate() > ins.BestDuo.WinRate() ||
			(ps.WinRate() == ins.BestDuo.WinRate() && ps.Wins > ins.BestDuo.Wins) ||
			(ps.WinRate() == ins.BestDuo.WinRate() && ps.Wins == ins.BestDuo.Wins && ps.Name < ins.BestDuo.Name) {
			cp := *ps
			ins.BestDuo = &cp
		}
	}

	// Nemesis: lowest winrate among opponents with >= minPairGames (must have beaten us at least twice).
	for _, ps := range opponents {
		if ps.Matches < minPairGames || ps.Losses < 2 {
			continue
		}
		if ins.Nemesis == nil ||
			ps.WinRate() < ins.Nemesis.WinRate() ||
			(ps.WinRate() == ins.Nemesis.WinRate() && ps.Losses > ins.Nemesis.Losses) ||
			(ps.WinRate() == ins.Nemesis.WinRate() && ps.Losses == ins.Nemesis.Losses && ps.Name < ins.Nemesis.Name) {
			cp := *ps
			ins.Nemesis = &cp
		}
	}

	if len(heroes) > 0 {
		list := make([]HeroStat, 0, len(heroes))
		for _, hs := range heroes {
			list = append(list, *hs)
		}
		sort.Slice(list, func(i, j int) bool {
			if list[i].Matches != list[j].Matches {
				return list[i].Matches > list[j].Matches
			}
			if list[i].Wins != list[j].Wins {
				return list[i].Wins > list[j].Wins
			}
			return list[i].Name < list[j].Name
		})
		if len(list) > topHeroesLimit {
			list = list[:topHeroesLimit]
		}
		ins.TopHeroes = list
	}

	// Season badges / achievements.
	if ins.BestWinStreak >= bountyStreakThreshold {
		ins.Achievements = append(ins.Achievements, fmt.Sprintf("🔥 Серия %dW", ins.BestWinStreak))
	}
	if hadImmortal {
		ins.Achievements = append(ins.Achievements, "👻 Неумирающий")
	}
	if hadButcher {
		ins.Achievements = append(ins.Achievements, "🩸 Мясник")
	}
	if hadAssistGod {
		ins.Achievements = append(ins.Achievements, "🤝 Бог помощи")
	}
	if medals.MVP >= 3 {
		ins.Achievements = append(ins.Achievements, "👑 MVP-машина")
	}
	if medals.SVP >= 3 {
		ins.Achievements = append(ins.Achievements, "🥈 Вечный SVP")
	}
	if totalMatches >= 20 {
		ins.Achievements = append(ins.Achievements, "⚔️ Ветеран")
	}

	return ins
}

// ComputeBatchStreaks calculates every player's current streak from matches.
func ComputeBatchStreaks(matches []models.Match) map[int]int {
	ordered := sortMatchesChronological(matches)
	streaks := make(map[int]int)
	for _, m := range ordered {
		for _, p := range m.Players {
			if p.PlayerID == 0 {
				continue
			}
			cur := streaks[p.PlayerID]
			if strings.EqualFold(p.Result, "WIN") {
				if cur >= 0 {
					streaks[p.PlayerID] = cur + 1
				} else {
					streaks[p.PlayerID] = 1
				}
			} else {
				if cur <= 0 {
					streaks[p.PlayerID] = cur - 1
				} else {
					streaks[p.PlayerID] = -1
				}
			}
		}
	}
	return streaks
}

// ComputeWeeklyDigest summarizes the highlights across matches in a time window.
func ComputeWeeklyDigest(matches []models.Match, medals map[int]models.Medals, periodDays int) *WeeklyDigest {
	ordered := sortMatchesChronological(matches)
	d := &WeeklyDigest{
		PeriodDays:   periodDays,
		TotalMatches: len(ordered),
	}
	if len(ordered) == 0 {
		return d
	}

	type acc struct {
		id           int
		name         string
		matches      int
		wins         int
		kills        int
		deaths       int
		assists      int
		curLoss      int
		maxLossRun   int
	}
	players := make(map[int]*acc)
	heroes := make(map[string]*HeroStat)

	var (
		bestKillScore = -1
		bestGame      *DigestHighlight
	)

	for _, m := range ordered {
		for _, p := range m.Players {
			if p.PlayerID == 0 {
				continue
			}
			st, ok := players[p.PlayerID]
			if !ok {
				st = &acc{id: p.PlayerID, name: p.PlayerName}
				players[p.PlayerID] = st
			}
			if p.PlayerName != "" {
				st.name = p.PlayerName
			}
			st.matches++
			st.kills += p.Kills
			st.deaths += p.Deaths
			st.assists += p.Assists

			won := strings.EqualFold(p.Result, "WIN")
			if won {
				st.wins++
				st.curLoss = 0
			} else {
				st.curLoss++
				if st.curLoss > st.maxLossRun {
					st.maxLossRun = st.curLoss
				}
			}

			// Single-game highlight weighted by kills + assists/2 - deaths/2.
			impact := p.Kills*2 + p.Assists - p.Deaths
			if impact > bestKillScore {
				bestKillScore = impact
				champNote := ""
				if ch := strings.TrimSpace(p.Champion); ch != "" && !strings.EqualFold(ch, "unknown") {
					champNote = " на " + ch
				}
				bestGame = &DigestHighlight{
					PlayerID: p.PlayerID,
					Name:     p.PlayerName,
					Summary:  fmt.Sprintf("**%d/%d/%d**%s", p.Kills, p.Deaths, p.Assists, champNote),
				}
			}

			if ch := strings.TrimSpace(p.Champion); ch != "" && !strings.EqualFold(ch, "unknown") {
				key := strings.ToLower(ch)
				hs, ok := heroes[key]
				if !ok {
					hs = &HeroStat{Name: ch}
					heroes[key] = hs
				}
				hs.Matches++
				if won {
					hs.Wins++
				}
				hs.Kills += p.Kills
				hs.Deaths += p.Deaths
				hs.Assists += p.Assists
			}
		}
	}

	d.UniquePlayers = len(players)
	d.BestSingleGame = bestGame

	// Player of the Week: min 3 matches (falls back to min 1 if quiet week).
	minGames := 3
	hasQualified := false
	for _, st := range players {
		if st.matches >= minGames {
			hasQualified = true
			break
		}
	}
	if !hasQualified {
		minGames = 1
	}

	var bestPlayer *acc
	for _, st := range players {
		if st.matches < minGames {
			continue
		}
		if bestPlayer == nil || compareDigestPlayer(st.wins, st.matches, st.kills, st.deaths, st.assists,
			bestPlayer.wins, bestPlayer.matches, bestPlayer.kills, bestPlayer.deaths, bestPlayer.assists) {
			bestPlayer = st
		}
	}
	if bestPlayer != nil {
		wr := float64(bestPlayer.wins) * 100 / float64(bestPlayer.matches)
		kda := calcSimpleKDA(bestPlayer.kills, bestPlayer.deaths, bestPlayer.assists)
		d.PlayerOfWeek = &DigestHighlight{
			PlayerID: bestPlayer.id,
			Name:     bestPlayer.name,
			Summary:  fmt.Sprintf("**%.0f%% WR** (%dW-%dL) · KDA `%.2f`", wr, bestPlayer.wins, bestPlayer.matches-bestPlayer.wins, kda),
		}
	}

	// MVP Machine of the week.
	bestMVPCount := 0
	for pid, m := range medals {
		if m.MVP <= 0 {
			continue
		}
		st, ok := players[pid]
		if !ok {
			continue
		}
		if m.MVP > bestMVPCount || (m.MVP == bestMVPCount && d.MVPMachine != nil && st.name < d.MVPMachine.Name) {
			bestMVPCount = m.MVP
			d.MVPMachine = &DigestHighlight{
				PlayerID: pid,
				Name:     st.name,
				Summary:  fmt.Sprintf("**%d MVP** за неделю", m.MVP),
			}
		}
	}

	// Tilt of the week (longest loss streak >= 3).
	bestTilt := 2
	for _, st := range players {
		if st.maxLossRun > bestTilt || (st.maxLossRun == bestTilt && d.TiltOfWeek != nil && st.name < d.TiltOfWeek.Name) {
			bestTilt = st.maxLossRun
			d.TiltOfWeek = &DigestHighlight{
				PlayerID: st.id,
				Name:     st.name,
				Summary:  fmt.Sprintf("серия **%d поражений подряд** — держись, бро!", st.maxLossRun),
			}
		}
	}

	// Most popular hero of the week.
	for _, hs := range heroes {
		if d.TopHero == nil || hs.Matches > d.TopHero.Matches || (hs.Matches == d.TopHero.Matches && hs.Wins > d.TopHero.Wins) {
			cp := *hs
			d.TopHero = &cp
		}
	}

	return d
}

func compareDigestPlayer(wA, mA, kA, dA, aA, wB, mB, kB, dB, aB int) bool {
	wrA := float64(wA) / float64(mA)
	wrB := float64(wB) / float64(mB)
	if wrA != wrB {
		return wrA > wrB
	}
	if wA != wB {
		return wA > wB
	}
	return calcSimpleKDA(kA, dA, aA) > calcSimpleKDA(kB, dB, aB)
}

func calcSimpleKDA(k, d, a int) float64 {
	if d == 0 {
		return float64(k + a)
	}
	return float64(k+a) / float64(d)
}

func sortMatchesChronological(matches []models.Match) []models.Match {
	out := make([]models.Match, len(matches))
	copy(out, matches)
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}
