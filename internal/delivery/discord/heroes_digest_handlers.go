package discord

import (
	"context"
	"fmt"
	"strings"

	"blackwatch/internal/application"

	"github.com/bwmarrin/discordgo"
)

func (b *Bot) newHeroesCommand() *discordgo.ApplicationCommand {
	return &discordgo.ApplicationCommand{
		Name:        "heroes",
		Description: "Указать до 3 мейн-героев MLBB для /profile и драфта",
		Options: []*discordgo.ApplicationCommandOption{
			{
				Type:         discordgo.ApplicationCommandOptionString,
				Name:         "hero1",
				Description:  "Основной герой #1",
				Required:     true,
				Autocomplete: true,
			},
			{
				Type:         discordgo.ApplicationCommandOptionString,
				Name:         "hero2",
				Description:  "Основной герой #2",
				Required:     false,
				Autocomplete: true,
			},
			{
				Type:         discordgo.ApplicationCommandOptionString,
				Name:         "hero3",
				Description:  "Основной герой #3",
				Required:     false,
				Autocomplete: true,
			},
		},
	}
}

func (b *Bot) newDigestCommand() *discordgo.ApplicationCommand {
	return &discordgo.ApplicationCommand{
		Name:        "digest",
		Description: "Еженедельный дайджест: игрок недели, MVP-машина, топ-герой и тильт недели",
	}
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
		"⭐ **%s**, ваши мейн-герои обновлены: **%s**\nТеперь их портреты отображаются на карточке `/profile` и видны капитанам на драфте!",
		name, strings.Join(chosen, " · ")), true)
}

func (b *Bot) handleDigest(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	digest, err := b.services.MatchService.GetWeeklyDigest(ctx)
	if err != nil {
		b.reportFailure(s, i, "digest", "⚠️ Не удалось собрать еженедельный дайджест.", err)
		return
	}

	if digest.TotalMatches == 0 {
		b.respondMessage(s, i, "📭 За последние 7 дней матчей ещё не было. Собирайтесь в лобби!", false)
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

func buildProfileHeroSlots(insights *application.PlayerInsights, favs []string) []ProfileHeroSlot {
	slots := make([]ProfileHeroSlot, 0, 3)
	seen := make(map[string]bool, 3)
	if insights != nil {
		for _, h := range insights.TopHeroes {
			if len(slots) >= 3 {
				break
			}
			key := strings.ToLower(strings.TrimSpace(h.Name))
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			slots = append(slots, ProfileHeroSlot{
				Name:     h.Name,
				Subtitle: fmt.Sprintf("%.0f%% WR · %d игр", h.WinRate(), h.Matches),
			})
		}
	}
	for _, fav := range favs {
		if len(slots) >= 3 {
			break
		}
		key := strings.ToLower(strings.TrimSpace(fav))
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		slots = append(slots, ProfileHeroSlot{
			Name:     fav,
			Subtitle: "МЕЙН",
		})
	}
	return slots
}
