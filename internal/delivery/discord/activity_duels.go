package discord

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"blackwatch/internal/application"
	"blackwatch/internal/domain"

	"github.com/bwmarrin/discordgo"
)

const (
	duelAcceptPrefix    = "duel_accept_"
	duelDeclinePrefix   = "duel_decline_"
	duelConcedePrefix   = "duel_concede_"
	duelRefWinAPrefix   = "duel_wina_"
	duelRefWinBPrefix   = "duel_winb_"
)

func (b *Bot) newDuelCommand() *discordgo.ApplicationCommand {
	minZero := 0.0
	return &discordgo.ApplicationCommand{
		Name:        "duel",
		Description: "Вызвать игрока на 1v1 дуэль (мид / зеркало) на ValCoins",
		Options: []*discordgo.ApplicationCommandOption{
			{
				Type:        discordgo.ApplicationCommandOptionUser,
				Name:        "opponent",
				Description: "Кого вызываете на 1v1",
				Required:    true,
			},
			{
				Type:         discordgo.ApplicationCommandOptionString,
				Name:         "hero",
				Description:  "Герой для зеркала 1v1 (опционально)",
				Required:     false,
				Autocomplete: true,
			},
			{
				Type:        discordgo.ApplicationCommandOptionInteger,
				Name:        "stake",
				Description: "Ставка в ValCoins с каждого (0–2000)",
				Required:    false,
				MinValue:    &minZero,
				MaxValue:    float64(application.DuelMaxStakeCoins),
			},
		},
	}
}

func (b *Bot) RegisterDuelHandlers() {
	b.session.AddHandler(b.wrapRecover(b.onDuelComponent))
}

func (b *Bot) handleDuel(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	member := interactionMember(i)
	if member == nil || member.User == nil {
		return
	}

	data := i.ApplicationCommandData()
	oppOpt, ok := commandOption(data, "opponent")
	if !ok {
		b.respondMessage(s, i, "⚠️ Укажите соперника.", true)
		return
	}
	oppUser := oppOpt.UserValue(s)
	if oppUser == nil || oppUser.Bot {
		b.respondMessage(s, i, "⚠️ Нельзя вызвать бота на дуэль.", true)
		return
	}
	if oppUser.ID == member.User.ID {
		b.respondMessage(s, i, "⚠️ Нельзя вызвать на дуэль самого себя.", true)
		return
	}

	heroName := ""
	if hOpt, ok := commandOption(data, "hero"); ok {
		raw := strings.TrimSpace(hOpt.StringValue())
		if raw != "" {
			if h, found := FindHero(raw); found {
				heroName = h.Name
			} else {
				heroName = raw
			}
		}
	}

	stake := 0
	if sOpt, ok := commandOption(data, "stake"); ok {
		stake = int(sOpt.IntValue())
	}

	duel, err := b.services.Activity.ChallengeDuel(
		ctx,
		b.guildID(i.GuildID),
		i.ChannelID,
		member.User.ID,
		displayName(member),
		oppUser.ID,
		oppUser.Username,
		heroName,
		stake,
	)
	if err != nil {
		if errors.Is(err, domain.ErrInsufficientPoints) || errors.Is(err, domain.ErrPlayerNotFound) {
			b.respondMessage(s, i, "⚠️ "+err.Error(), true)
			return
		}
		b.respondMessage(s, i, "⚠️ Не удалось создать вызов на дуэль.", true)
		return
	}

	heroLine := "Любые герои / по договорённости"
	if duel.Hero != "" {
		heroLine = fmt.Sprintf("**Зеркало на %s**", duel.Hero)
	}
	stakeLine := fmt.Sprintf("Без ставки *(+%d 🪙 победителю)*", application.DuelWinBonusCoins)
	if duel.Stake > 0 {
		stakeLine = fmt.Sprintf("**%d 🪙** с каждого *(банк %d 🪙 + %d 🪙 бонус)*",
			duel.Stake, duel.Stake*2, application.DuelWinBonusCoins)
	}

	embed := &discordgo.MessageEmbed{
		Title: fmt.Sprintf("⚔️ ВЫЗОВ НА 1v1 ДУЭЛЬ #%d", duel.ID),
		Description: fmt.Sprintf(
			"<@%s> бросает перчатку <@%s>!\n\n"+
				"🎭 **Условие:** %s\n"+
				"🪙 **Ставка:** %s\n\n"+
				"*Примешь вызов или сольёшься на глазах у всего сервера?*",
			duel.ChallengerID, duel.OpponentID, heroLine, stakeLine,
		),
		Color: colorRed,
		Footer: &discordgo.MessageEmbedFooter{
			Text: "Классика 1v1 мид: до 1-й крови (FB) или сноса башни",
		},
	}

	b.respond(s, i, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Content: fmt.Sprintf("<@%s> тебе вызов на 1v1!", duel.OpponentID),
			Embeds:  []*discordgo.MessageEmbed{embed},
			Components: []discordgo.MessageComponent{
				discordgo.ActionsRow{Components: []discordgo.MessageComponent{
					discordgo.Button{Label: "Принять дуэль", Style: discordgo.SuccessButton, CustomID: fmt.Sprintf("%s%d", duelAcceptPrefix, duel.ID), Emoji: &discordgo.ComponentEmoji{Name: "⚔️"}},
					discordgo.Button{Label: "Слиться", Style: discordgo.DangerButton, CustomID: fmt.Sprintf("%s%d", duelDeclinePrefix, duel.ID), Emoji: &discordgo.ComponentEmoji{Name: "🐔"}},
				}},
			},
		},
	})
}

func (b *Bot) onDuelComponent(s *discordgo.Session, i *discordgo.InteractionCreate) {
	if i.Type != discordgo.InteractionMessageComponent {
		return
	}
	customID := i.MessageComponentData().CustomID
	isDuel := strings.HasPrefix(customID, duelAcceptPrefix) ||
		strings.HasPrefix(customID, duelDeclinePrefix) ||
		strings.HasPrefix(customID, duelConcedePrefix) ||
		strings.HasPrefix(customID, duelRefWinAPrefix) ||
		strings.HasPrefix(customID, duelRefWinBPrefix)
	if !isDuel {
		return
	}

	ctx, cancel := b.opContext(interactionTimeout)
	defer cancel()

	if !b.guardComponent(ctx, s, i.Interaction) {
		return
	}

	member := interactionMember(i.Interaction)
	if member == nil || member.User == nil {
		return
	}
	userID := member.User.ID

	switch {
	case strings.HasPrefix(customID, duelAcceptPrefix):
		duelID := parseID(strings.TrimPrefix(customID, duelAcceptPrefix))
		duel, err := b.services.Activity.AcceptDuel(ctx, duelID, userID)
		if err != nil {
			if errors.Is(err, domain.ErrInsufficientPoints) || errors.Is(err, domain.ErrPlayerNotFound) {
				b.respondMessage(s, i.Interaction, "⚠️ У одного из участников не хватает ValCoins (или не привязан `/bind`).", true)
				return
			}
			b.respondMessage(s, i.Interaction, "⚠️ Принять вызов может только приглашённый соперник.", true)
			return
		}

		heroLine := "Любые герои"
		if duel.Hero != "" {
			heroLine = duel.Hero
		}
		embed := &discordgo.MessageEmbed{
			Title: fmt.Sprintf("🔥 ДУЭЛЬ #%d В ИГРЕ!", duel.ID),
			Description: fmt.Sprintf(
				"🔵 <@%s> **VS** 🔴 <@%s>\n🎭 Герой: **%s** · 🪙 Ставка: **%d 🪙**\n\n"+
					"После боя проигравший жмёт **«🏳️ Я проиграл»** (моментальный расчёт 24/7), либо итог фиксирует судья.",
				duel.ChallengerID, duel.OpponentID, heroLine, duel.Stake,
			),
			Color: colorGold,
		}
		b.respond(s, i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseUpdateMessage,
			Data: &discordgo.InteractionResponseData{
				Content: fmt.Sprintf("⚔️ **Дуэль #%d принята!** <@%s> vs <@%s>", duel.ID, duel.ChallengerID, duel.OpponentID),
				Embeds:  []*discordgo.MessageEmbed{embed},
				Components: []discordgo.MessageComponent{
					discordgo.ActionsRow{Components: []discordgo.MessageComponent{
						discordgo.Button{Label: "Я проиграл (отдать победу)", Style: discordgo.SecondaryButton, CustomID: fmt.Sprintf("%s%d", duelConcedePrefix, duel.ID), Emoji: &discordgo.ComponentEmoji{Name: "🏳️"}},
						discordgo.Button{Label: fmt.Sprintf("Судья: %s WIN", truncateRunes(duel.ChallengerName, 14)), Style: discordgo.SuccessButton, CustomID: fmt.Sprintf("%s%d", duelRefWinAPrefix, duel.ID)},
						discordgo.Button{Label: fmt.Sprintf("Судья: %s WIN", truncateRunes(duel.OpponentName, 14)), Style: discordgo.DangerButton, CustomID: fmt.Sprintf("%s%d", duelRefWinBPrefix, duel.ID)},
					}},
				},
			},
		})

	case strings.HasPrefix(customID, duelDeclinePrefix):
		duelID := parseID(strings.TrimPrefix(customID, duelDeclinePrefix))
		duel, err := b.services.Activity.DeclineDuel(duelID, userID)
		if err != nil {
			b.respondMessage(s, i.Interaction, "⚠️ Отклонить вызов могут только участники дуэли.", true)
			return
		}
		text := fmt.Sprintf("🐔 **<@%s> слился с дуэли #%d против <@%s>!**", duel.OpponentID, duel.ID, duel.ChallengerID)
		if userID == duel.ChallengerID {
			text = fmt.Sprintf("🚫 **<@%s> отозвал вызов на дуэль #%d.**", duel.ChallengerID, duel.ID)
		}
		b.respond(s, i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseUpdateMessage,
			Data: &discordgo.InteractionResponseData{
				Content:    text,
				Embeds:     []*discordgo.MessageEmbed{},
				Components: []discordgo.MessageComponent{},
			},
		})

	case strings.HasPrefix(customID, duelConcedePrefix):
		duelID := parseID(strings.TrimPrefix(customID, duelConcedePrefix))
		duel, ok := b.services.Activity.GetDuel(duelID)
		if !ok || duel.Status != application.DuelAccepted {
			b.respondMessage(s, i.Interaction, "ℹ️ Дуэль уже завершена.", true)
			return
		}
		var winnerID string
		switch userID {
		case duel.ChallengerID:
			winnerID = duel.OpponentID
		case duel.OpponentID:
			winnerID = duel.ChallengerID
		default:
			b.respondMessage(s, i.Interaction, "⚠️ Сдаться может только участник дуэли.", true)
			return
		}
		b.finishDuelInteraction(ctx, s, i, duelID, winnerID)

	case strings.HasPrefix(customID, duelRefWinAPrefix), strings.HasPrefix(customID, duelRefWinBPrefix):
		if !b.requireReferee(s, i.Interaction) {
			return
		}
		isA := strings.HasPrefix(customID, duelRefWinAPrefix)
		prefix := duelRefWinBPrefix
		if isA {
			prefix = duelRefWinAPrefix
		}
		duelID := parseID(strings.TrimPrefix(customID, prefix))
		duel, ok := b.services.Activity.GetDuel(duelID)
		if !ok || duel.Status != application.DuelAccepted {
			b.respondMessage(s, i.Interaction, "ℹ️ Дуэль уже завершена.", true)
			return
		}
		winnerID := duel.OpponentID
		if isA {
			winnerID = duel.ChallengerID
		}
		b.finishDuelInteraction(ctx, s, i, duelID, winnerID)
	}
}

func (b *Bot) finishDuelInteraction(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate, duelID int, winnerID string) {
	duel, err := b.services.Activity.ResolveDuel(ctx, duelID, winnerID)
	if err != nil {
		b.respondMessage(s, i.Interaction, "⚠️ Не удалось завершить дуэль.", true)
		return
	}
	loserID := duel.OpponentID
	if winnerID == duel.OpponentID {
		loserID = duel.ChallengerID
	}

	gain := duel.Stake + application.DuelWinBonusCoins
	embed := &discordgo.MessageEmbed{
		Title: fmt.Sprintf("🏆 ДУЭЛЬ #%d ЗАВЕРШЕНА!", duel.ID),
		Description: fmt.Sprintf(
			"👑 Победитель: <@%s> (**+%d %s**)\n"+
				"💀 Проигравший: <@%s>",
			winnerID, gain, domain.CurrencySymbol, loserID,
		),
		Color: colorGreen,
	}
	b.respond(s, i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{
			Content:    fmt.Sprintf("🏆 **<@%s> победил в дуэли #%d!**", winnerID, duel.ID),
			Embeds:     []*discordgo.MessageEmbed{embed},
			Components: []discordgo.MessageComponent{},
		},
	})
}

func displayName(m *discordgo.Member) string {
	if m == nil {
		return ""
	}
	if m.Nick != "" {
		return m.Nick
	}
	if m.User != nil {
		return m.User.Username
	}
	return ""
}
