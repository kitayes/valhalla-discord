package discord

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"

	"blackwatch/internal/application"
	"blackwatch/internal/domain"
	"blackwatch/internal/models"

	"github.com/bwmarrin/discordgo"
)

func (b *Bot) handleTop(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	sortBy := "mmr"
	options := i.ApplicationCommandData().Options
	if len(options) > 0 {
		sortBy = options[0].StringValue()
	}

	stats, err := b.services.MatchService.GetLeaderboard(ctx, sortBy)
	if err != nil {
		b.reportFailure(s, i, "top", "⚠️ Не удалось получить лидерборд. Попробуйте позже.", err)
		return
	}

	if len(stats) == 0 {
		b.respondMessage(s, i, "Статистики пока нет. Сыграйте матч!", false)
		return
	}

	playerIDs := make([]int, len(stats))
	for idx, p := range stats {
		playerIDs[idx] = p.ID
	}
	mmrs, err := b.services.Lobby.GetPlayerMMRsBatch(ctx, playerIDs)
	if err != nil {
		b.logger.Warn("top: failed to load batch MMRs: %v", err)
		mmrs = map[int]int{}
	}
	streaks, err := b.services.MatchService.GetBatchStreaks(ctx)
	if err != nil {
		b.logger.Warn("top: failed to load batch streaks: %v", err)
		streaks = map[int]int{}
	}

	if strings.EqualFold(sortBy, "mmr") {
		sort.Slice(stats, func(a, b int) bool {
			ma, mb := mmrOrBase(mmrs, stats[a].ID), mmrOrBase(mmrs, stats[b].ID)
			if ma != mb {
				return ma > mb
			}
			wra, wrb := calculateWinRate(stats[a]), calculateWinRate(stats[b])
			if wra != wrb {
				return wra > wrb
			}
			return calculateKDA(stats[a].Kills, stats[a].Deaths, stats[a].Assists) >
				calculateKDA(stats[b].Kills, stats[b].Deaths, stats[b].Assists)
		})
	}

	topCount := topPlayersLimit
	if len(stats) < topCount {
		topCount = len(stats)
	}

	var sb strings.Builder
	cardRows := make([]LeaderboardRow, 0, topCount)
	for idx, p := range stats[:topCount] {
		medal := getMedalEmoji(idx)
		wr := calculateWinRate(p)
		kda := calculateKDA(p.Kills, p.Deaths, p.Assists)
		mmr := mmrOrBase(mmrs, p.ID)
		tier := domain.DetermineTier(mmr)
		tierDot := tierEmoji(tier)
		st := streaks[p.ID]

		if strings.EqualFold(sortBy, "mmr") {
			sb.WriteString(fmt.Sprintf("%s %s **%s** — **`%d MMR`** (`%s`) · WR `%.0f%%` · KDA `%.2f` (%d игр)",
				medal, tierDot, p.Name, mmr, tier, wr, kda, p.Matches))
		} else {
			sb.WriteString(fmt.Sprintf("%s %s — WR: `%.0f%%` | KDA: `%.2f` | `%d MMR` (%d игр)",
				medal, p.Name, wr, kda, mmr, p.Matches))
		}
		if p.MVP > 0 {
			sb.WriteString(fmt.Sprintf(" 🏅×%d", p.MVP))
		}
		if st >= 3 {
			sb.WriteString(fmt.Sprintf(" 🔥%dW", st))
		}
		sb.WriteString("\n")

		cardRows = append(cardRows, LeaderboardRow{
			Rank:    idx + 1,
			Name:    p.Name,
			Tier:    tier,
			MMR:     mmr,
			WinRate: wr,
			KDA:     kda,
			Matches: p.Matches,
			MVP:     p.MVP,
			Streak:  st,
		})
	}

	title := "🏆 Таблица лидеров — Рейтинг MMR"
	cardTitle := "ТОП-10 — РЕЙТИНГ MMR"
	switch strings.ToLower(sortBy) {
	case "kda":
		title = "🏆 Таблица лидеров (по KDA)"
		cardTitle = "ТОП-10 — ПО KDA"
	case "winrate":
		title = "🏆 Таблица лидеров (по Винрейту)"
		cardTitle = "ТОП-10 — ПО ВИНРЕЙТУ"
	}

	embed := &discordgo.MessageEmbed{
		Title:       title,
		Description: sb.String(),
		Color:       colorGold,
		Footer:      &discordgo.MessageEmbedFooter{Text: "Valhalla Ranked Season · Тиры SS → F · 🔥 = серия 3+ побед"},
	}

	var files []*discordgo.File
	if pngBytes, err := RenderLeaderboardCard(LeaderboardCardData{
		Title:    cardTitle,
		Subtitle: fmt.Sprintf("Всего игроков в рейтинге: %d", len(stats)),
		Rows:     cardRows,
	}); err != nil {
		b.logger.Warn("top: failed to render leaderboard PNG: %v", err)
	} else {
		embed.Image = &discordgo.MessageEmbedImage{URL: "attachment://leaderboard.png"}
		files = []*discordgo.File{{
			Name:        "leaderboard.png",
			ContentType: "image/png",
			Reader:      bytes.NewReader(pngBytes),
		}}
	}

	b.respond(s, i, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Embeds: []*discordgo.MessageEmbed{embed},
			Files:  files,
		},
	})
}

func mmrOrBase(mmrs map[int]int, playerID int) int {
	if v, ok := mmrs[playerID]; ok && v > 0 {
		return v
	}
	return domain.BaseMMR
}

func tierEmoji(t domain.Tier) string {
	switch t {
	case domain.TierSS:
		return "🏆"
	case domain.TierS:
		return "🟣"
	case domain.TierA:
		return "🔵"
	case domain.TierB:
		return "🟢"
	case domain.TierC:
		return "⚪"
	case domain.TierD:
		return "🟠"
	case domain.TierF:
		return "🔴"
	default:
		return "▫️"
	}
}

func (b *Bot) handleDigest(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	digest, err := b.services.MatchService.GetWeeklyDigest(ctx)
	if err != nil {
		b.reportFailure(s, i, "digest", "⚠️ Не удалось собрать еженедельный дайджест.", err)
		return
	}

	if digest.TotalMatches == 0 {
		b.respondMessage(s, i, "📭 За последние 7 дней матчей ещё не было. Собирайтесь на Трибуну!", false)
		return
	}

	var fields []*discordgo.MessageEmbedField
	if digest.PlayerOfWeek != nil {
		fields = append(fields, &discordgo.MessageEmbedField{
			Name:   "🏆 Игрок недели",
			Value:  fmt.Sprintf("**%s** — %s", digest.PlayerOfWeek.Name, digest.PlayerOfWeek.Summary),
			Inline: false,
		})
	}
	if digest.MVPMachine != nil {
		fields = append(fields, &discordgo.MessageEmbedField{
			Name:   "👑 MVP-машина недели",
			Value:  fmt.Sprintf("**%s** — %s", digest.MVPMachine.Name, digest.MVPMachine.Summary),
			Inline: true,
		})
	}
	if digest.BestSingleGame != nil {
		fields = append(fields, &discordgo.MessageEmbedField{
			Name:   "🩸 Лучшая катка недели",
			Value:  fmt.Sprintf("**%s** — %s", digest.BestSingleGame.Name, digest.BestSingleGame.Summary),
			Inline: true,
		})
	}
	if digest.TopHero != nil {
		fields = append(fields, &discordgo.MessageEmbedField{
			Name:   "🎭 Самый популярный герой",
			Value:  fmt.Sprintf("**%s** — %d игр (WR `%.0f%%`)", digest.TopHero.Name, digest.TopHero.Matches, digest.TopHero.WinRate()),
			Inline: true,
		})
	}
	if digest.TiltOfWeek != nil {
		fields = append(fields, &discordgo.MessageEmbedField{
			Name:   "🧊 Тильт недели",
			Value:  fmt.Sprintf("**%s** — %s", digest.TiltOfWeek.Name, digest.TiltOfWeek.Summary),
			Inline: false,
		})
	}

	embed := &discordgo.MessageEmbed{
		Title: "📰 Дайджест недели — Valhalla Mix League",
		Description: fmt.Sprintf("За последние **%d дней** сыграно **%d матчей**, участвовало **%d игроков**.",
			digest.PeriodDays, digest.TotalMatches, digest.UniquePlayers),
		Color:  colorGold,
		Fields: fields,
		Footer: &discordgo.MessageEmbedFooter{Text: "Valhalla Community · Итоги недели"},
	}

	b.respond(s, i, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{Embeds: []*discordgo.MessageEmbed{embed}},
	})
}

func (b *Bot) handleHeroes(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	id, name, ok := b.callerProfile(s, i)
	if !ok {
		return
	}

	data := i.ApplicationCommandData()
	var chosen []string
	seen := make(map[string]bool, 3)

	for _, optName := range []string{"hero1", "hero2", "hero3"} {
		opt, exists := commandOption(data, optName)
		if !exists {
			continue
		}
		raw := strings.TrimSpace(opt.StringValue())
		if raw == "" {
			continue
		}
		hero, found := FindHero(raw)
		if !found {
			b.respondMessage(s, i, fmt.Sprintf(
				"⚠️ Герой **%s** не найден в базе MLBB (%d героев). Выберите героя из подсказок автодополнения.",
				raw, HeroCatalogCount()), true)
			return
		}
		key := strings.ToLower(hero.Name)
		if seen[key] {
			continue
		}
		seen[key] = true
		chosen = append(chosen, hero.Name)
	}

	if len(chosen) == 0 {
		b.respondMessage(s, i, "⚠️ Укажите хотя бы одного героя.", true)
		return
	}

	if err := b.services.MatchService.SetFavoriteHeroes(ctx, id, chosen); err != nil {
		b.reportFailure(s, i, "heroes", "⚠️ Не удалось сохранить любимых героев. Попробуйте позже.", err)
		return
	}

	b.respondMessage(s, i, fmt.Sprintf(
		"⭐ **%s**, ваши любимые герои обновлены: **%s**\nТеперь они отображаются портретами в `/profile` и видны капитанам на драфте!",
		name, strings.Join(chosen, " · ")), true)
}

// resolveTargetPlayer works out whose profile a command is asking about.
//
// Nobody knows their own numeric id, so the id argument is gone: with no
// arguments the command answers about the caller, resolved through the Discord
// binding. A nickname still works for the many profiles that came out of
// screenshots and have nobody bound to them.
//
// Answers the interaction and reports false when the target cannot be resolved.
func (b *Bot) resolveTargetPlayer(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) (int, string, bool) {
	data := i.ApplicationCommandData()

	if opt, ok := commandOption(data, "nickname"); ok {
		nickname := strings.TrimSpace(opt.StringValue())
		id, name, err := b.services.MatchService.FindPlayerByName(ctx, nickname)
		if err != nil {
			b.respondMessage(s, i, fmt.Sprintf("⚠️ Игрок **%s** не найден.", nickname), true)
			return 0, "", false
		}
		return id, name, true
	}

	if opt, ok := commandOption(data, "user"); ok {
		target := opt.UserValue(s)
		if target == nil {
			b.respondMessage(s, i, "⚠️ Не удалось определить пользователя.", true)
			return 0, "", false
		}
		id, name, err := b.services.MatchService.GetPlayerByDiscordID(ctx, target.ID)
		if err != nil {
			b.respondMessage(s, i, fmt.Sprintf("⚠️ У <@%s> нет привязанного профиля.", target.ID), true)
			return 0, "", false
		}
		return id, name, true
	}

	return b.callerProfile(s, i)
}

// commandOption finds a named option, which is how optional arguments have to
// be read: Discord sends only the options the user actually filled in, so
// indexing into the slice by position lands on the wrong one.
func commandOption(data discordgo.ApplicationCommandInteractionData, name string) (*discordgo.ApplicationCommandInteractionDataOption, bool) {
	for _, opt := range data.Options {
		if opt.Name == name {
			return opt, true
		}
	}
	return nil, false
}

func (b *Bot) handleProfile(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	id, _, ok := b.resolveTargetPlayer(ctx, s, i)
	if !ok {
		return
	}

	p, err := b.services.MatchService.GetPlayerStatsByID(ctx, id)
	if err != nil {
		b.respondMessage(s, i, fmt.Sprintf("Игрок с ID %d не найден.", id), true)
		return
	}

	wr := calculateWinRate(p)
	kda := calculateKDA(p.Kills, p.Deaths, p.Assists)
	color := getColorByWinRate(wr)

	insights, insErr := b.services.MatchService.GetPlayerInsights(ctx, id)
	if insErr != nil {
		b.logger.Warn("profile: failed to compute insights for player %d: %v", id, insErr)
		insights = &application.PlayerInsights{}
	}

	mmr := domain.BaseMMR
	if mmrs, err := b.services.Lobby.GetPlayerMMRsBatch(ctx, []int{id}); err == nil {
		mmr = mmrOrBase(mmrs, id)
	} else {
		b.logger.Warn("profile: failed to read MMR for player %d: %v", id, err)
	}
	tier := domain.DetermineTier(mmr)

	// Load up to 15 recent MMR shifts for the PNG sparkline and profile footer.
	history, histErr := b.services.Lobby.GetMMRHistory(ctx, id, 15)
	if histErr != nil {
		b.logger.Warn("profile: failed to read MMR history for player %d: %v", id, histErr)
	}

	embed := &discordgo.MessageEmbed{
		Title: fmt.Sprintf("Профиль: %s (ID: %d)", p.Name, id),
		Color: color,
		Fields: []*discordgo.MessageEmbedField{
			{Name: "Рейтинг", Value: fmt.Sprintf("**%d** MMR — %s", mmr, domain.FormatTierDisplay(tier)), Inline: false},
			{Name: "Матчей", Value: fmt.Sprintf("%d (%dW / %dL)", p.Matches, p.Wins, p.Losses), Inline: true},
			{Name: "Винрейт", Value: fmt.Sprintf("%.1f%%", wr), Inline: true},
			{Name: "KDA", Value: fmt.Sprintf("%.2f (`%d/%d/%d`)", kda, p.Kills, p.Deaths, p.Assists), Inline: true},
		},
	}

	// Streak, Form, Rivalry & Achievements
	if len(insights.RecentForm) > 0 {
		var formSB strings.Builder
		for _, won := range insights.RecentForm {
			if won {
				formSB.WriteString("🟩")
			} else {
				formSB.WriteString("🟥")
			}
		}
		if insights.BountyTarget() {
			formSB.WriteString(fmt.Sprintf("  🎯 **BOUNTY: %dW подряд!**", insights.CurrentStreak))
		} else if insights.OnFire() {
			formSB.WriteString(fmt.Sprintf("  🔥 **ON FIRE (%dW)**", insights.CurrentStreak))
		} else if insights.CurrentStreak <= -3 {
			formSB.WriteString(fmt.Sprintf("  🧊 **%dL подряд**", -insights.CurrentStreak))
		}
		embed.Fields = append(embed.Fields, &discordgo.MessageEmbedField{
			Name:   "Форма",
			Value:  formSB.String(),
			Inline: false,
		})
	}

	if insights.BestDuo != nil || insights.Nemesis != nil {
		var rivLines []string
		if insights.BestDuo != nil {
			rivLines = append(rivLines, fmt.Sprintf("🤝 **Лучший дуо:** %s — `%.0f%%` (%dW-%dL)",
				insights.BestDuo.Name, insights.BestDuo.WinRate(), insights.BestDuo.Wins, insights.BestDuo.Losses))
		}
		if insights.Nemesis != nil {
			rivLines = append(rivLines, fmt.Sprintf("💀 **Главный враг:** %s — `%.0f%%` (%dW-%dL)",
				insights.Nemesis.Name, insights.Nemesis.WinRate(), insights.Nemesis.Wins, insights.Nemesis.Losses))
		}
		embed.Fields = append(embed.Fields, &discordgo.MessageEmbedField{
			Name:   "Соперники и дуо",
			Value:  strings.Join(rivLines, "\n"),
			Inline: false,
		})
	}

	favHeroes, favErr := b.services.MatchService.GetFavoriteHeroes(ctx, id)
	if favErr != nil {
		b.logger.Warn("profile: failed to load favorite heroes for player %d: %v", id, favErr)
	}

	if len(insights.TopHeroes) > 0 {
		var hParts []string
		for _, h := range insights.TopHeroes {
			hParts = append(hParts, fmt.Sprintf("**%s** — `%.0f%%` WR · `%.2f` KDA (%d игр)",
				h.Name, h.WinRate(), h.KDA(), h.Matches))
		}
		embed.Fields = append(embed.Fields, &discordgo.MessageEmbedField{
			Name:   "Топ герои (матчи)",
			Value:  strings.Join(hParts, "\n"),
			Inline: false,
		})
	}
	if len(favHeroes) > 0 {
		embed.Fields = append(embed.Fields, &discordgo.MessageEmbedField{
			Name:   "⭐ Любимые герои",
			Value:  strings.Join(favHeroes, " · "),
			Inline: false,
		})
	}

	if len(insights.Achievements) > 0 {
		embed.Fields = append(embed.Fields, &discordgo.MessageEmbedField{
			Name:   "Достижения сезона",
			Value:  strings.Join(insights.Achievements, " · "),
			Inline: false,
		})
	}

	if lifetime, err := b.services.MatchService.GetLifetimeMedals(ctx, id); err != nil {
		b.logger.Warn("profile: failed to get lifetime medals for player %d: %v", id, err)
	} else if lifetime.MVP > p.MVP || lifetime.SVP > p.SVP {
		embed.Fields = append(embed.Fields, &discordgo.MessageEmbedField{
			Name:   "Медали (сезон / всего)",
			Value:  fmt.Sprintf("🏅 MVP: %d (%d) | 🥈 SVPG: %d (%d)", p.MVP, lifetime.MVP, p.SVP, lifetime.SVP),
			Inline: false,
		})
	} else {
		embed.Fields = append(embed.Fields, &discordgo.MessageEmbedField{
			Name:   "Медали (сезон)",
			Value:  fmt.Sprintf("🏅 MVP: %d | 🥈 SVPG: %d", p.MVP, p.SVP),
			Inline: false,
		})
	}

	// Render esports PNG profile passport with circular hero portraits.
	cardData := buildProfileCardData(p, id, mmr, tier, insights, history, favHeroes)
	var files []*discordgo.File
	if pngBytes, err := RenderProfileCard(cardData); err != nil {
		b.logger.Warn("profile: failed to render PNG card for player %d: %v", id, err)
	} else {
		embed.Image = &discordgo.MessageEmbedImage{URL: "attachment://profile.png"}
		files = []*discordgo.File{{
			Name:        "profile.png",
			ContentType: "image/png",
			Reader:      bytes.NewReader(pngBytes),
		}}
	}

	b.respond(s, i, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Embeds: []*discordgo.MessageEmbed{embed},
			Files:  files,
		},
	})
}

func buildProfileCardData(
	p *application.PlayerStats,
	id, mmr int,
	tier domain.Tier,
	insights *application.PlayerInsights,
	history []models.MMRChange,
	favHeroes []string,
) ProfileCardData {
	// history comes newest-first; build chronological points for sparkline.
	var mmrPoints []int
	if len(history) > 0 {
		mmrPoints = make([]int, 0, len(history)+1)
		mmrPoints = append(mmrPoints, history[len(history)-1].Before)
		for idx := len(history) - 1; idx >= 0; idx-- {
			mmrPoints = append(mmrPoints, history[idx].After)
		}
	}

	var bestDuo, nemesis string
	if insights.BestDuo != nil {
		bestDuo = fmt.Sprintf("%s (%.0f%% · %dW-%dL)", insights.BestDuo.Name, insights.BestDuo.WinRate(), insights.BestDuo.Wins, insights.BestDuo.Losses)
	}
	if insights.Nemesis != nil {
		nemesis = fmt.Sprintf("%s (%.0f%% · %dW-%dL)", insights.Nemesis.Name, insights.Nemesis.WinRate(), insights.Nemesis.Wins, insights.Nemesis.Losses)
	}

	// Build up to 3 hero portrait slots: auto-tracked match heroes first, then
	// fill remaining slots with player-chosen favorite heroes ("МЕЙН").
	heroSlots := make([]ProfileHeroSlot, 0, 3)
	seenHeroes := make(map[string]bool, 3)
	for _, h := range insights.TopHeroes {
		if len(heroSlots) >= 3 {
			break
		}
		key := normalizeHeroKey(h.Name)
		seenHeroes[key] = true
		heroSlots = append(heroSlots, ProfileHeroSlot{
			Name:     h.Name,
			Subtitle: fmt.Sprintf("%.0f%% · %.1f KDA", h.WinRate(), h.KDA()),
		})
	}
	for _, fav := range favHeroes {
		if len(heroSlots) >= 3 {
			break
		}
		key := normalizeHeroKey(fav)
		if seenHeroes[key] {
			continue
		}
		seenHeroes[key] = true
		heroSlots = append(heroSlots, ProfileHeroSlot{
			Name:     fav,
			Subtitle: "МЕЙН",
		})
	}

	badges := make([]string, 0, len(insights.Achievements))
	for _, a := range insights.Achievements {
		// Strip leading emoji token for clean TTF rendering.
		parts := strings.SplitN(strings.TrimSpace(a), " ", 2)
		if len(parts) == 2 {
			badges = append(badges, parts[1])
		} else {
			badges = append(badges, a)
		}
	}

	return ProfileCardData{
		PlayerName:    p.Name,
		PlayerID:      id,
		MMR:           mmr,
		Tier:          tier,
		Matches:       p.Matches,
		Wins:          p.Wins,
		Losses:        p.Losses,
		Kills:         p.Kills,
		Deaths:        p.Deaths,
		Assists:       p.Assists,
		MVP:           p.MVP,
		SVP:           p.SVP,
		CurrentStreak: insights.CurrentStreak,
		BestWinStreak: insights.BestWinStreak,
		RecentForm:    insights.RecentForm,
		MMRPoints:     mmrPoints,
		BestDuo:       bestDuo,
		Nemesis:       nemesis,
		HeroSlots:     heroSlots,
		Badges:        badges,
	}
}

func (b *Bot) handlePlayersList(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	players, err := b.services.MatchService.GetPlayerList(ctx)
	if err != nil {
		b.reportFailure(s, i, "players", "⚠️ Не удалось получить список игроков. Попробуйте позже.", err)
		return
	}

	var sb strings.Builder
	sb.WriteString("Список зарегистрированных игроков:\n\n")
	for _, p := range players {
		sb.WriteString(fmt.Sprintf("`[%d]` **%s**\n", p.ID, p.Name))
	}

	b.respondMessage(s, i, truncateMessage(sb.String()), false)
}

func (b *Bot) handleHistory(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	id, name, ok := b.resolveTargetPlayer(ctx, s, i)
	if !ok {
		return
	}

	lines, err := b.services.MatchService.GetHistoryByID(ctx, id)
	if err != nil {
		b.reportFailure(s, i, "history", "⚠️ Не удалось получить историю матчей.", err)
		return
	}

	if len(lines) == 0 {
		b.respondMessage(s, i, fmt.Sprintf("У игрока **%s** нет истории матчей.", name), false)
		return
	}

	embed := &discordgo.MessageEmbed{
		Title:       fmt.Sprintf("История матчей: %s", name),
		Description: strings.Join(lines, "\n"),
		Color:       colorBlue,
		Footer:      &discordgo.MessageEmbedFooter{Text: "ID Матча | Результат | K/D/A | Дата"},
	}

	b.respond(s, i, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{Embeds: []*discordgo.MessageEmbed{embed}},
	})
}

// =====================================================================
// DANGEROUS COMMANDS with confirmation buttons
// =====================================================================

func (b *Bot) handleWipePlayer(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	id := int(i.ApplicationCommandData().Options[0].IntValue())
	name, _ := b.services.MatchService.GetPlayerNameByID(ctx, id)
	if name == "" {
		name = fmt.Sprintf("ID:%d", id)
	}
	b.respond(s, i, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Content: fmt.Sprintf("⚠️ **Вы уверены, что хотите удалить игрока %s (ID: %d)?**\n\nЭто действие необратимо!", name, id),
			Flags:   discordgo.MessageFlagsEphemeral,
			Components: []discordgo.MessageComponent{
				discordgo.ActionsRow{
					Components: []discordgo.MessageComponent{
						discordgo.Button{
							Label:    "🔴 Да, удалить",
							Style:    discordgo.DangerButton,
							CustomID: fmt.Sprintf("confirm_wipe_player_%d", id),
						},
						discordgo.Button{
							Label:    "🟢 Отмена",
							Style:    discordgo.SuccessButton,
							CustomID: "cancel_wipe_player",
						},
					},
				},
			},
		},
	})
}

func (b *Bot) handleResetPlayer(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	options := i.ApplicationCommandData().Options
	id := int(options[0].IntValue())
	name, _ := b.services.MatchService.GetPlayerNameByID(ctx, id)
	if name == "" {
		name = fmt.Sprintf("ID:%d", id)
	}
	b.respond(s, i, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Content: fmt.Sprintf("⚠️ **Сбросить сезонную статистику игрока %s (ID: %d)?**", name, id),
			Flags:   discordgo.MessageFlagsEphemeral,
			Components: []discordgo.MessageComponent{
				discordgo.ActionsRow{
					Components: []discordgo.MessageComponent{
						discordgo.Button{
							Label:    "🟡 Да, сбросить",
							Style:    discordgo.DangerButton,
							CustomID: fmt.Sprintf("confirm_reset_player_%d", id),
						},
						discordgo.Button{
							Label:    "🟢 Отмена",
							Style:    discordgo.SuccessButton,
							CustomID: "cancel_reset_player",
						},
					},
				},
			},
		},
	})
}

func (b *Bot) handleWipe(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	b.respond(s, i, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Content: "⚠️ **Вы уверены, что хотите полностью очистить базу данных? Это действие необратимо!**\n\nВсе матчи, игроки и статистика будут удалены.",
			Flags:   discordgo.MessageFlagsEphemeral,
			Components: []discordgo.MessageComponent{
				discordgo.ActionsRow{
					Components: []discordgo.MessageComponent{
						discordgo.Button{
							Label:    "🔴 Да, очистить всё",
							Style:    discordgo.DangerButton,
							CustomID: "confirm_wipe",
						},
						discordgo.Button{
							Label:    "🟢 Отмена",
							Style:    discordgo.SuccessButton,
							CustomID: "cancel_wipe",
						},
					},
				},
			},
		},
	})
}

func (b *Bot) handleReset(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	b.respond(s, i, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Content: "⚠️ **Сбросить сезонную статистику всех игроков?**",
			Flags:   discordgo.MessageFlagsEphemeral,
			Components: []discordgo.MessageComponent{
				discordgo.ActionsRow{
					Components: []discordgo.MessageComponent{
						discordgo.Button{
							Label:    "🟡 Да, сбросить сезон",
							Style:    discordgo.DangerButton,
							CustomID: "confirm_reset",
						},
						discordgo.Button{
							Label:    "🟢 Отмена",
							Style:    discordgo.SuccessButton,
							CustomID: "cancel_reset",
						},
					},
				},
			},
		},
	})
}

// =====================================================================
// Admin commands (safe, no confirmation needed or already deferred)
// =====================================================================

func (b *Bot) handleExport(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	b.deferResponse(s, i, false)

	data, err := b.services.MatchService.GetExcelReport(ctx)
	if err != nil {
		b.reportFailureEdit(s, i, "export", "⚠️ Не удалось сформировать отчёт.", err)
		return
	}

	content := "Ваш отчет готов!"
	b.editResponse(s, i, &discordgo.WebhookEdit{
		Content: &content,
		Files: []*discordgo.File{
			{Name: "статистика.xlsx", Reader: bytes.NewReader(data)},
		},
	})
}

func (b *Bot) handleSetTimer(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	options := i.ApplicationCommandData().Options
	dateStr := options[0].StringValue()

	err := b.services.MatchService.SetTimer(ctx, dateStr)
	if err != nil {
		b.reportFailure(s, i, "set_timer", "⚠️ Не удалось установить дату начала сезона. Проверьте формат.", err)
	} else {
		b.respondMessage(s, i, fmt.Sprintf("Дата начала сезона установлена: %s", dateStr), false)
	}
}

func (b *Bot) handleSyncSheet(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	b.deferResponse(s, i, false)

	url, err := b.services.MatchService.SyncToGoogleSheet(ctx)
	if err != nil {
		b.reportFailureEdit(s, i, "sync_sheet", "⚠️ Не удалось синхронизировать таблицу.", err)
		return
	}

	b.editContent(s, i, fmt.Sprintf("Таблица успешно обновлена!\nСсылка: %s", url))
}

func (b *Bot) handleDeleteMatch(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	id := i.ApplicationCommandData().Options[0].IntValue()

	err := b.services.MatchService.DeleteMatch(ctx, int(id))
	if err != nil {
		b.respondMessage(s, i, fmt.Sprintf("Ошибка удаления: %v", err), true)
		return
	}

	b.respondMessage(s, i, fmt.Sprintf("Матч #%d успешно удален из базы.", id), false)
}

func (b *Bot) handleRenamePlayer(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	opts := i.ApplicationCommandData().Options
	id := int(opts[0].IntValue())
	newName := opts[1].StringValue()

	oldName, err := b.services.MatchService.GetPlayerNameByID(ctx, id)
	if err != nil {
		b.respondMessage(s, i, fmt.Sprintf("Игрок с ID %d не найден.", id), true)
		return
	}

	err = b.services.MatchService.RenamePlayer(ctx, id, newName)
	if err != nil {
		b.reportFailure(s, i, "rename_player", "⚠️ Не удалось переименовать игрока.", err)
		return
	}

	b.respondMessage(s, i, fmt.Sprintf("Игрок переименован:\n**%s** → **%s**", oldName, newName), false)
}

func (b *Bot) handleUpdateNick(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	opts := i.ApplicationCommandData().Options
	id := int(opts[0].IntValue())
	newName := opts[1].StringValue()

	oldName, err := b.services.MatchService.GetPlayerNameByID(ctx, id)
	if err != nil {
		b.respondMessage(s, i, fmt.Sprintf("Игрок с ID %d не найден.", id), true)
		return
	}

	b.deferResponse(s, i, false)

	err = b.services.MatchService.RenamePlayer(ctx, id, newName)
	if err != nil {
		b.reportFailureEdit(s, i, "rename_player", "⚠️ Не удалось переименовать игрока.", err)
		return
	}

	b.goBackground("sync-sheet-after-rename", backgroundTimeout, func(bg context.Context) {
		if _, err := b.services.MatchService.SyncToGoogleSheet(bg); err != nil {
			b.logger.Error("update_nick: failed to sync sheet: %v", err)
		}
	})

	b.editContent(s, i, fmt.Sprintf("✅ Никнейм обновлён!\n**%s** → **%s**\n\nКаскадное переименование: все прошлые матчи, база данных и Google Таблицы обновлены.", oldName, newName))
}

func (b *Bot) handleScreenshots(ctx context.Context, s *discordgo.Session, m *discordgo.MessageCreate) {
	var imageAttachments []*discordgo.MessageAttachment
	for _, att := range m.Attachments {
		filename := strings.ToLower(att.Filename)
		if strings.HasSuffix(filename, ".png") ||
			strings.HasSuffix(filename, ".jpg") ||
			strings.HasSuffix(filename, ".jpeg") {
			imageAttachments = append(imageAttachments, att)
		}
	}

	if len(imageAttachments) == 0 {
		return
	}

	// One token per attachment, and the whole batch is refused together: taking
	// them one at a time left the tokens already consumed spent on a batch that
	// was then dropped, so the user paid for work that never ran.
	userID := m.Author.ID
	taken := 0
	for range imageAttachments {
		if err := b.rateLimiter.Allow(userID, uploadBurstPerUser, uploadRefillPerUser); err != nil {
			b.rateLimiter.Refund(userID, taken)
			b.logger.Warn("Rate limit exceeded for user %s (%d screenshot(s) requested)", userID, len(imageAttachments))
			b.sendChannelMessage(s, m.ChannelID,
				"⚠️ Слишком много запросов. Пожалуйста, подождите немного перед следующей загрузкой.")
			return
		}
		taken++
	}

	b.startTyping(s, m.ChannelID)
	msg := b.sendChannelMessage(s, m.ChannelID,
		fmt.Sprintf("⏳ Анализирую %d скриншот(ов)...", len(imageAttachments)))

	expectedPlayers, _ := b.getThreadPlayers(m.ChannelID)

	type result struct {
		parsed *models.MatchResult
		err    error
		index  int
	}

	results := make([]result, len(imageAttachments))
	semaphore := make(chan struct{}, 3)

	var wg sync.WaitGroup
	for i, att := range imageAttachments {
		wg.Add(1)
		go func(idx int, attachment *discordgo.MessageAttachment) {
			defer wg.Done()
			semaphore <- struct{}{}
			defer func() { <-semaphore }()
			parsed, err := b.services.MatchService.ProcessImageFromURLWithPlayers(ctx, attachment.URL, expectedPlayers)
			results[idx] = result{parsed: parsed, err: err, index: idx}
		}(i, att)
	}
	wg.Wait()

	if msg != nil {
		if err := s.ChannelMessageDelete(m.ChannelID, msg.ID); err != nil {
			b.logger.Warn("discord: failed to delete progress message in %s: %v", m.ChannelID, err)
		}
	}

	var (
		successCount, duplicateCount, errorCount int
		messages                                 []string
		lastParsed                               *models.MatchResult
	)

	for _, res := range results {
		if res.err != nil {
			if errors.Is(res.err, domain.ErrDuplicateMatch) {
				duplicateCount++
			} else {
				errorCount++
				messages = append(messages,
					fmt.Sprintf("❌ Скриншот %d: %v", res.index+1, res.err))
			}
			continue
		}

		if res.parsed == nil {
			errorCount++
			messages = append(messages,
				fmt.Sprintf("❌ Скриншот %d: пустой результат распознавания", res.index+1))
			continue
		}

		successCount++
		lastParsed = res.parsed
		line := fmt.Sprintf("✅ Скриншот %d: Матч #%d записан", res.index+1, res.parsed.MatchID)
		if medals := formatMedals(res.parsed); medals != "" {
			line += " " + medals
		}
		messages = append(messages, line)

		b.attachMedalsToLobbyMatch(ctx, m.ChannelID, res.parsed)
	}

	summary := fmt.Sprintf("**Обработано: %d скриншотов**\n✅ Успешно: %d\n⚠️ Дубликаты: %d\n❌ Ошибки: %d",
		len(imageAttachments), successCount, duplicateCount, errorCount)

	if len(messages) > 0 {
		summary += "\n\n" + strings.Join(messages, "\n")
	}

	// If this screenshot landed in an active lobby match thread, post a compact
	// parsed roster breakdown + 1-click Referee Confirm buttons right here so
	// the referee does not have to hunt for the original match card.
	var (
		confirmEmbed      *discordgo.MessageEmbed
		confirmComponents []discordgo.MessageComponent
	)
	if lastParsed != nil {
		if lobbyMatch, err := b.services.Lobby.GetMatchByThreadID(ctx, m.ChannelID); err == nil && lobbyMatch != nil && lobbyMatch.Status == models.LobbyMatchStatusActive {
			confirmEmbed, confirmComponents = b.buildScreenshotConfirmCard(ctx, lobbyMatch, lastParsed)
		}
	}

	if confirmEmbed != nil {
		if _, err := s.ChannelMessageSendComplex(m.ChannelID, &discordgo.MessageSend{
			Content:    summary,
			Embeds:     []*discordgo.MessageEmbed{confirmEmbed},
			Components: confirmComponents,
		}); err != nil {
			b.logger.Warn("screenshots: failed to send confirm card in %s: %v", m.ChannelID, err)
		}
	} else {
		s.ChannelMessageSend(m.ChannelID, summary)
	}

	// Archive the thread if screenshots were processed in a known match thread
	if len(expectedPlayers) > 0 {
		b.archiveThreadIfMatchFinished(ctx, s, m.ChannelID)
	}
}

func (b *Bot) buildScreenshotConfirmCard(ctx context.Context, lobbyMatch *models.LobbyMatch, parsed *models.MatchResult) (*discordgo.MessageEmbed, []discordgo.MessageComponent) {
	allIDs := concatIDs(lobbyMatch.TeamAIDs, lobbyMatch.TeamBIDs)
	nameMap, err := b.services.MatchService.GetPlayerNamesByIDs(ctx, allIDs)
	if err != nil {
		nameMap = map[int]string{}
	}

	teamANorm := make(map[string]bool, len(lobbyMatch.TeamAIDs))
	for _, id := range lobbyMatch.TeamAIDs {
		if n := strings.ToLower(strings.TrimSpace(nameMap[id])); n != "" {
			teamANorm[n] = true
		}
	}
	teamBNorm := make(map[string]bool, len(lobbyMatch.TeamBIDs))
	for _, id := range lobbyMatch.TeamBIDs {
		if n := strings.ToLower(strings.TrimSpace(nameMap[id])); n != "" {
			teamBNorm[n] = true
		}
	}

	var (
		winsA, winsB int
		winLines     []string
		loseLines    []string
	)
	for _, p := range parsed.Players {
		heroTag := ""
		if ch := strings.TrimSpace(p.Champion); ch != "" {
			heroTag = " (" + ch + ")"
		}
		row := fmt.Sprintf("• **%s**%s — `%d/%d/%d`", p.PlayerName, heroTag, p.Kills, p.Deaths, p.Assists)
		low := strings.ToLower(strings.TrimSpace(p.PlayerName))
		if strings.EqualFold(p.Result, "WIN") {
			winLines = append(winLines, row)
			if teamANorm[low] {
				winsA++
			} else if teamBNorm[low] {
				winsB++
			}
		} else {
			loseLines = append(loseLines, row)
		}
	}

	suggested := ""
	header := fmt.Sprintf("📸 Итоги по скриншоту — Матч #%d", lobbyMatch.ID)
	desc := "Судья, проверьте распознанные данные и закройте матч кнопкой ниже:"
	if winsA > winsB && winsA >= 2 {
		suggested = domain.TeamA
		desc = fmt.Sprintf("🤖 **Распознан победитель: 🔵 Team A** *(совпадений: %d/5)*.\nСудья, нажмите кнопку ниже для закрытия матча и начисления MMR:", winsA)
	} else if winsB > winsA && winsB >= 2 {
		suggested = domain.TeamB
		desc = fmt.Sprintf("🤖 **Распознан победитель: 🔴 Team B** *(совпадений: %d/5)*.\nСудья, нажмите кнопку ниже для закрытия матча и начисления MMR:", winsB)
	}

	var fields []*discordgo.MessageEmbedField
	if len(winLines) > 0 {
		fields = append(fields, &discordgo.MessageEmbedField{Name: "✅ Победители (WIN)", Value: strings.Join(winLines, "\n"), Inline: true})
	}
	if len(loseLines) > 0 {
		fields = append(fields, &discordgo.MessageEmbedField{Name: "❌ Проигравшие (LOSE)", Value: strings.Join(loseLines, "\n"), Inline: true})
	}

	embed := &discordgo.MessageEmbed{
		Title:       header,
		Description: desc,
		Color:       colorGreen,
		Fields:      fields,
		Footer:      &discordgo.MessageEmbedFooter{Text: "Кнопки доступны только судье (SUDЬЯ) или админу · MVP/SVP бонусы применятся автоматически"},
	}

	labelA := "Team A WIN"
	labelB := "Team B WIN"
	if suggested == domain.TeamA {
		labelA = "✅ Подтвердить: Team A WIN"
	} else if suggested == domain.TeamB {
		labelB = "✅ Подтвердить: Team B WIN"
	}

	components := []discordgo.MessageComponent{
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: labelA, Style: discordgo.SuccessButton, CustomID: fmt.Sprintf("%s_%d", buttonTeamAWin, lobbyMatch.ID), Emoji: &discordgo.ComponentEmoji{Name: "🏆"}},
			discordgo.Button{Label: labelB, Style: discordgo.DangerButton, CustomID: fmt.Sprintf("%s_%d", buttonTeamBWin, lobbyMatch.ID), Emoji: &discordgo.ComponentEmoji{Name: "🏆"}},
		}},
	}
	return embed, components
}

// attachMedalsToLobbyMatch records the medals recognised on a screenshot onto
// the lobby match the thread belongs to, so the referee closing the match awards
// the MVP/SVPG bonus. Screenshots posted outside a match thread only count
// towards the global medal tallies.
func (b *Bot) attachMedalsToLobbyMatch(ctx context.Context, channelID string, parsed *models.MatchResult) {
	if parsed == nil || (parsed.MVP == "" && parsed.SVP == "") {
		return
	}

	match, err := b.services.Lobby.GetMatchByThreadID(ctx, channelID)
	if err != nil || match == nil {
		return // not a match thread — nothing to attach to
	}

	if err := b.services.Lobby.SaveMedals(ctx, match.ID, parsed.MVP, parsed.SVP); err != nil {
		b.logger.Error("match: failed to save medals for #%d: %v", match.ID, err)
		return
	}
	b.logger.Info("match: medals recorded for #%d — MVP: %q, SVP: %q", match.ID, parsed.MVP, parsed.SVP)
}

// formatMedals renders the recognised medals for the upload summary.
func formatMedals(parsed *models.MatchResult) string {
	var parts []string
	if parsed.MVP != "" {
		parts = append(parts, fmt.Sprintf("🏅 MVP: **%s**", parsed.MVP))
	}
	if parsed.SVP != "" {
		parts = append(parts, fmt.Sprintf("🥈 SVPG: **%s**", parsed.SVP))
	}
	return strings.Join(parts, " | ")
}

func (b *Bot) handleLink(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	// The profile comes from the caller's own Discord binding, never from an
	// argument. /link used to take any player id and hand out a code for it, so
	// anyone could claim anyone's profile from Telegram — and with /unlink
	// equally open, the "already linked" guard was two commands away from being
	// bypassed. Both platforms now attach to the row the caller already owns.
	playerID, playerName, ok := b.callerProfile(s, i)
	if !ok {
		return
	}

	code, err := b.services.ProfileLinkService.GenerateLinkCodeByID(ctx, playerID)
	if err != nil {
		b.reportFailure(s, i, "link", "⚠️ Не удалось выдать код привязки.", err)
		return
	}

	embed := &discordgo.MessageEmbed{
		Title:       "🔗 Код привязки Telegram",
		Description: fmt.Sprintf("Отправьте этот код боту в Telegram:\n\n```\n/link %s\n```\n\n⏰ Код действителен 10 минут", code),
		Color:       colorBlue,
		Fields: []*discordgo.MessageEmbedField{
			{Name: "Игрок", Value: fmt.Sprintf("%s (ID: %d)", playerName, playerID), Inline: true},
		},
		Footer: &discordgo.MessageEmbedFooter{Text: "Valhalla Profile Sync"},
	}

	b.respond(s, i, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Embeds: []*discordgo.MessageEmbed{embed},
			Flags:  discordgo.MessageFlagsEphemeral,
		},
	})
}

// handleUnlink releases the caller's own Telegram binding. See handleLink for
// why the profile is not taken from an argument.
func (b *Bot) handleUnlink(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	playerID, playerName, ok := b.callerProfile(s, i)
	if !ok {
		return
	}
	if err := b.services.ProfileLinkService.UnlinkPlayerID(ctx, playerID); err != nil {
		b.reportFailure(s, i, "unlink", "⚠️ Не удалось отвязать аккаунт.", err)
		return
	}
	b.respondMessage(s, i, fmt.Sprintf("✅ Telegram аккаунт отвязан от профиля **%s**", playerName), true)
}

// handleUnlinkPlayer releases someone else's Telegram binding. Admin-only, the
// counterpart of /unbind_player on the Discord side of the same profile.
func (b *Bot) handleUnlinkPlayer(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	playerID := int(i.ApplicationCommandData().Options[0].IntValue())
	playerName, err := b.services.MatchService.GetPlayerNameByID(ctx, playerID)
	if err != nil {
		b.reportFailure(s, i, "unlink_player",
			fmt.Sprintf("⚠️ Игрок с ID %d не найден.", playerID), err)
		return
	}
	if err := b.services.ProfileLinkService.UnlinkPlayerID(ctx, playerID); err != nil {
		b.reportFailure(s, i, "unlink_player", "⚠️ Не удалось отвязать аккаунт.", err)
		return
	}
	b.respondMessage(s, i, fmt.Sprintf("✅ Telegram отвязан от профиля **%s** (ID: %d)", playerName, playerID), false)
}

// callerProfile resolves the player the caller has claimed with /bind.
//
// It answers the interaction and reports false when there is no binding, so the
// commands that act on "your profile" have exactly one place that decides whose
// profile that is.
func (b *Bot) callerProfile(s *discordgo.Session, i *discordgo.Interaction) (int, string, bool) {
	member := interactionMember(i)
	if member == nil {
		b.respondMessage(s, i, "⚠️ Эта команда работает только на сервере.", true)
		return 0, "", false
	}

	ctx, cancel := b.opContext(interactionTimeout)
	defer cancel()

	id, name, err := b.services.MatchService.GetPlayerByDiscordID(ctx, member.User.ID)
	if err != nil {
		if errors.Is(err, domain.ErrPlayerNotFound) {
			b.respond(s, i, &discordgo.InteractionResponse{
				Type: discordgo.InteractionResponseChannelMessageWithSource,
				Data: &discordgo.InteractionResponseData{
					Content:    "⚠️ Ваш Discord не привязан к профилю.\n\nНажмите кнопку и укажите свой ник в игре.",
					Components: bindPromptComponents(),
					Flags:      discordgo.MessageFlagsEphemeral,
				},
			})
			return 0, "", false
		}
		b.reportFailure(s, i, "caller profile", "⚠️ Не удалось определить ваш профиль. Попробуйте позже.", err)
		return 0, "", false
	}
	return id, name, true
}

// =====================================================================
// FAQ Commands
// =====================================================================

func (b *Bot) handleFAQ(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	if b.services.FAQService == nil {
		b.respondMessage(s, i, "⚠️ FAQ-сервис не настроен. Укажите DEEPSEEK_KEY в .env", true)
		return
	}
	question := i.ApplicationCommandData().Options[0].StringValue()
	if len(strings.TrimSpace(question)) < 3 {
		b.respondMessage(s, i, "⚠️ Задайте вопрос длиной хотя бы 3 символа.", true)
		return
	}

	b.deferResponse(s, i, false)

	answer := b.services.FAQService.AnswerQuestion(ctx, question)
	b.editContent(s, i, answer)
}

func (b *Bot) handleFAQReload(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	if b.services.FAQService == nil {
		b.respondMessage(s, i, "⚠️ FAQ-сервис не настроен.", true)
		return
	}
	if err := b.services.FAQService.ReloadFAQ(); err != nil {
		b.reportFailure(s, i, "faq_reload", "❌ Не удалось перезагрузить базу знаний FAQ.", err)
		return
	}
	b.respondMessage(s, i, "✅ База знаний FAQ перезагружена.", true)
}

// handleFAQAutoAnswer responds to plain text messages in the FAQ channel automatically.
//
// Every answer is a paid DeepSeek call, so it is rate limited per user: without
// it, anyone could run up the API bill just by typing in the channel.
func (b *Bot) handleFAQAutoAnswer(ctx context.Context, s *discordgo.Session, m *discordgo.MessageCreate) {
	if b.services.FAQService == nil {
		return
	}
	if strings.HasPrefix(m.Content, "/") || strings.HasPrefix(m.Content, "!") {
		return
	}

	if err := b.faqRateLimiter.AllowRate(m.Author.ID, faqBurstPerUser, faqRefillPerUser); err != nil {
		b.logger.Warn("faq: rate limit exceeded for user %s", m.Author.ID)
		return
	}

	b.startTyping(s, m.ChannelID)
	answer := b.services.FAQService.AnswerQuestion(ctx, m.Content)
	if _, err := s.ChannelMessageSend(m.ChannelID, truncateMessage(fmt.Sprintf("<@%s>, %s", m.Author.ID, answer))); err != nil {
		b.logger.Error("faq: failed to post auto answer: %v", err)
	}
}

func (b *Bot) handleTelegramProfile(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	// Someone else's profile is admin-only, and the answer is always ephemeral.
	//
	// This printed a stranger's @username and Telegram ID into the channel for
	// anyone who typed a name — a public command handing out other people's
	// contact details. /link and /whoami next to it were already ephemeral.
	member := interactionMember(i)
	if member == nil {
		b.respondMessage(s, i, "⚠️ Эта команда работает только на сервере.", true)
		return
	}

	playerName := ""
	if opts := i.ApplicationCommandData().Options; len(opts) > 0 {
		playerName = opts[0].StringValue()
	}

	if playerName == "" {
		_, own, ok := b.callerProfile(s, i)
		if !ok {
			return
		}
		playerName = own
	} else if !b.isAdmin(member.User.ID) {
		_, own, ok := b.callerProfile(s, i)
		if !ok {
			return
		}
		if !strings.EqualFold(playerName, own) {
			b.respondMessage(s, i,
				"⛔ Чужой Telegram-профиль может посмотреть только админ. Свой — `/telegram_profile` без аргумента.", true)
			return
		}
	}

	profile, err := b.services.ProfileLinkService.GetLinkedProfile(ctx, playerName)
	if err != nil {
		b.reportFailure(s, i, "telegram_profile", "⚠️ Не удалось получить профиль.", err)
		return
	}
	if profile == nil {
		b.respondMessage(s, i, fmt.Sprintf("Профиль **%s** не привязан к Telegram", playerName), true)
		return
	}

	tgInfo := "Не привязан"
	if profile.TelegramID != nil {
		tgInfo = fmt.Sprintf("@%s (ID: %d)", profile.TelegramUsername, *profile.TelegramID)
	}

	embed := &discordgo.MessageEmbed{
		Title: fmt.Sprintf("📱 Telegram профиль: %s", playerName),
		Color: colorTelegramBlue,
		Fields: []*discordgo.MessageEmbedField{
			{Name: "Telegram", Value: tgInfo, Inline: false},
			{Name: "Игровой ник", Value: valueOrDefault(profile.GameNickname, "Не указан"), Inline: true},
			{Name: "Game ID", Value: valueOrDefault(profile.GameID, "—"), Inline: true},
			{Name: "Zone ID", Value: valueOrDefault(profile.ZoneID, "—"), Inline: true},
			{Name: "⭐ Звёзды", Value: fmt.Sprintf("%d", profile.Stars), Inline: true},
			{Name: "🎮 Роль", Value: valueOrDefault(profile.MainRole, "Не указана"), Inline: true},
		},
		Footer: &discordgo.MessageEmbedFooter{Text: "Valhalla Profile Sync"},
	}

	b.respond(s, i, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Embeds: []*discordgo.MessageEmbed{embed},
			Flags:  discordgo.MessageFlagsEphemeral,
		},
	})
}

// =====================================================================
// Confirmation button handlers (register in bot.go via RegisterDangerButtonHandlers)
// =====================================================================

// RegisterDangerButtonHandlers registers handlers for confirm/cancel buttons of dangerous commands.
func (b *Bot) RegisterDangerButtonHandlers() {
	b.session.AddHandler(b.wrapRecover(b.onDangerButton))
}

func (b *Bot) onDangerButton(s *discordgo.Session, i *discordgo.InteractionCreate) {
	if i.Type != discordgo.InteractionMessageComponent {
		return
	}

	data := i.MessageComponentData()
	if !strings.HasPrefix(data.CustomID, "confirm_") && !strings.HasPrefix(data.CustomID, "cancel_") {
		return
	}

	// The confirmation buttons live on an ephemeral message, but these actions
	// wipe the database — re-check the caller instead of trusting that only the
	// original admin can reach them.
	ctx, cancel := b.opContext(interactionTimeout)
	defer cancel()

	if !b.guardComponent(ctx, s, i.Interaction) {
		return
	}
	member := interactionMember(i.Interaction)
	if member == nil || !b.isAdmin(member.User.ID) {
		b.respondMessage(s, i.Interaction, "У вас нет прав.", true)
		return
	}

	switch {
	case strings.HasPrefix(data.CustomID, "confirm_wipe_player_"):
		id, ok := parseIDFromPrefix(data.CustomID, "confirm_wipe_player_")
		if !ok {
			b.rejectMalformedDangerButton(s, i.Interaction, data.CustomID)
			return
		}
		b.executeWipePlayer(ctx, s, i.Interaction, id)
	case strings.HasPrefix(data.CustomID, "confirm_reset_player_"):
		id, ok := parseIDFromPrefix(data.CustomID, "confirm_reset_player_")
		if !ok {
			b.rejectMalformedDangerButton(s, i.Interaction, data.CustomID)
			return
		}
		b.executeResetPlayer(ctx, s, i.Interaction, id)
	case data.CustomID == "confirm_wipe":
		b.executeWipe(ctx, s, i.Interaction)
	case data.CustomID == "confirm_reset":
		b.executeReset(ctx, s, i.Interaction)
	case data.CustomID == "cancel_wipe_player",
		data.CustomID == "cancel_reset_player",
		data.CustomID == "cancel_wipe",
		data.CustomID == "cancel_reset":
		b.respond(s, i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseUpdateMessage,
			Data: &discordgo.InteractionResponseData{
				Content:    "✅ Операция отменена.",
				Components: []discordgo.MessageComponent{},
			},
		})
	}
}

func (b *Bot) executeWipePlayer(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction, playerID int) {
	if err := b.services.MatchService.WipePlayerByID(ctx, playerID); err != nil {
		b.logger.Error("wipe_player: failed to wipe player %d: %v", playerID, err)
		b.updateWithError(s, i, fmt.Sprintf("❌ Не удалось удалить игрока с ID %d.", playerID))
		return
	}
	b.respond(s, i, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{
			Content:    fmt.Sprintf("✅ Игрок с ID **%d** и вся его статистика полностью удалены.", playerID),
			Components: []discordgo.MessageComponent{},
		},
	})
}

func (b *Bot) executeResetPlayer(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction, playerID int) {
	// The reset is keyed by name, so the name must be the real one. Falling back
	// to a literal "Unknown" on a failed lookup pointed a destructive operation
	// at whichever player happened to carry that nickname.
	name, err := b.services.MatchService.GetPlayerNameByID(ctx, playerID)
	if err != nil {
		b.logger.Error("reset_player: cannot resolve player %d: %v", playerID, err)
		b.updateWithError(s, i, fmt.Sprintf("❌ Не удалось найти игрока с ID %d. Сброс отменён.", playerID))
		return
	}

	if err := b.services.MatchService.ResetPlayer(ctx, name, "now"); err != nil {
		b.logger.Error("reset_player: failed to reset %s (ID: %d): %v", name, playerID, err)
		b.updateWithError(s, i, fmt.Sprintf("❌ Не удалось сбросить статистику игрока **%s**.", name))
		return
	}
	b.respond(s, i, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{
			Content:    fmt.Sprintf("✅ Статистика игрока **%s** (ID: %d) сброшена.", name, playerID),
			Components: []discordgo.MessageComponent{},
		},
	})
}

// updateWithError replaces a confirmation message with a failure notice and
// strips its buttons.
//
// The text is written for the operator, not copied from the error: err.Error()
// on these paths is a raw driver message and went straight into a Discord
// channel. The detail belongs in the log.
func (b *Bot) updateWithError(s *discordgo.Session, i *discordgo.Interaction, msg string) {
	b.respond(s, i, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{
			Content:    truncateMessage(msg),
			Components: []discordgo.MessageComponent{},
		},
	})
}

func (b *Bot) executeWipe(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	b.deferResponse(s, i, true)
	if err := b.services.MatchService.WipeAllData(ctx); err != nil {
		b.logger.Error("wipe: failed to wipe all data: %v", err)
		b.editContent(s, i, "❌ Ошибка при очистке. Подробности в логах.")
		return
	}
	b.editContent(s, i, "✅ База данных полностью очищена, Google Таблица сброшена.")
}

func (b *Bot) executeReset(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	b.deferResponse(s, i, true)
	if err := b.services.MatchService.ResetGlobal(ctx); err != nil {
		b.logger.Error("reset: failed to reset season: %v", err)
		b.editContent(s, i, "❌ Не удалось сбросить сезон. Подробности в логах.")
		return
	}
	b.editContent(s, i, "✅ Сезонная статистика всех игроков сброшена.")
}

// parseIDFromPrefix extracts an int from a custom ID like "confirm_wipe_player_42".
//
// It reports failure instead of falling back to 0: these IDs address destructive
// operations, and a swallowed parse error turned a malformed button into
// "player 0 deleted successfully" over a no-op.
func parseIDFromPrefix(customID, prefix string) (int, bool) {
	id, err := strconv.Atoi(strings.TrimPrefix(customID, prefix))
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// rejectMalformedDangerButton refuses a confirmation whose target cannot be read.
func (b *Bot) rejectMalformedDangerButton(s *discordgo.Session, i *discordgo.Interaction, customID string) {
	b.logger.Error("discord: malformed danger button custom ID %q", customID)
	b.respond(s, i, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{
			Content:    "⚠️ Некорректная кнопка подтверждения. Повторите команду.",
			Components: []discordgo.MessageComponent{},
		},
	})
}

// archiveThreadIfMatchFinished checks if the match linked to this thread is finished and archives it.
func (b *Bot) archiveThreadIfMatchFinished(ctx context.Context, s *discordgo.Session, threadID string) {
	match, err := b.services.Lobby.GetMatchByThreadID(ctx, threadID)
	if err != nil {
		b.logger.Error("discord: cannot resolve match for thread %s, not archiving: %v", threadID, err)
		return
	}
	if match == nil || match.Status != models.LobbyMatchStatusFinished {
		return
	}

	// Send final message before archiving
	names, err := b.services.Lobby.GetPlayerNamesByMatchID(ctx, match.ID)
	if err != nil {
		b.logger.Warn("discord: cannot list participants of match #%d: %v", match.ID, err)
	}
	winMsg := fmt.Sprintf("🏁 **Матч #%d завершён.** Ветка будет архивирована.\nУчастники: %s",
		match.ID, strings.Join(names, ", "))
	if _, err := s.ChannelMessageSend(threadID, winMsg); err != nil {
		b.logger.Warn("discord: cannot post closing note to thread %s: %v", threadID, err)
	}

	// Archive the thread
	archived := true
	_, err = s.ChannelEdit(threadID, &discordgo.ChannelEdit{Archived: &archived})
	if err != nil {
		b.logger.Warn("match: failed to archive thread %s: %v", threadID, err)
	} else {
		b.logger.Info("match: thread %s archived after match #%d finished", threadID, match.ID)
		// Clean up memory cache
		b.deleteThreadPlayers(threadID)
		b.deleteMatchPlayers(match.ID)
	}
}
