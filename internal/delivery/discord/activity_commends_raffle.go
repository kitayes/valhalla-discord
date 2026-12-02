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
	buttonCommendMatchPrefix = "commend_open_"
	selectCommendMatchPrefix = "commend_pick_"
)

func (b *Bot) newRaffleDrawCommand() *discordgo.ApplicationCommand {
	return &discordgo.ApplicationCommand{
		Name:        "raffle_draw",
		Description: "Провести взвешенный розыгрыш алмазов MLBB среди владельцев билетов (Админы)",
		Options: []*discordgo.ApplicationCommandOption{
			{
				Type:        discordgo.ApplicationCommandOptionString,
				Name:        "prize",
				Description: "Описание приза (например: 500 алмазов MLBB)",
				Required:    true,
			},
			{
				Type:        discordgo.ApplicationCommandOptionBoolean,
				Name:        "reset_tickets",
				Description: "Сбросить билеты после розыгрыша? (по умолчанию: да)",
				Required:    false,
			},
		},
	}
}

func (b *Bot) RegisterCommendHandlers() {
	b.session.AddHandler(b.wrapRecover(b.onCommendComponent))
}

func (b *Bot) handleRaffleDraw(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	member := interactionMember(i)
	if member == nil || member.User == nil || !b.isAdmin(member.User.ID) {
		b.respondMessage(s, i, "У вас нет прав.", true)
		return
	}
	data := i.ApplicationCommandData()
	prize := "Алмазы MLBB"
	if opt, ok := commandOption(data, "prize"); ok && strings.TrimSpace(opt.StringValue()) != "" {
		prize = strings.TrimSpace(opt.StringValue())
	}
	resetTickets := true
	if opt, ok := commandOption(data, "reset_tickets"); ok {
		resetTickets = opt.BoolValue()
	}

	res, err := b.services.Activity.DrawRaffleWinner(ctx, resetTickets)
	if err != nil {
		if errors.Is(err, application.ErrNoRaffleTickets) {
			b.respondMessage(s, i, "🎟️ Пока ни у кого нет билетов розыгрыша! Игроки могут купить их в `/shop`.", true)
			return
		}
		b.reportFailure(s, i, "raffle_draw", "⚠️ Не удалось провести розыгрыш.", err)
		return
	}

	winnerMention := fmt.Sprintf("**%s**", res.Winner.Name)
	if res.Winner.DiscordID != "" {
		winnerMention = fmt.Sprintf("<@%s> (**%s**)", res.Winner.DiscordID, res.Winner.Name)
	}
	chance := float64(res.Winner.Tickets) * 100.0 / float64(res.TotalTickets)
	resetNote := "Все билеты сброшены — стартует новый раунд розыгрыша!"
	if !resetTickets {
		resetNote = "Билеты сохранены у участников."
	}

	embed := &discordgo.MessageEmbed{
		Title: "💎 РОЗЫГРЫШ АЛМАЗОВ VALHALLA!",
		Description: fmt.Sprintf(
			"🎁 **Приз:** %s\n\n"+
				"🎉 **Победитель:** %s\n"+
				"🎟️ Билетов у победителя: **%d** из **%d** *(шанс %.1f%%)*\n"+
				"👥 Всего участников: **%d**\n\n"+
				"*%s*",
			prize, winnerMention, res.Winner.Tickets, res.TotalTickets, chance, res.Participants, resetNote,
		),
		Color: colorGold,
	}

	content := "🎉 Поздравляем победителя розыгрыша!"
	if res.Winner.DiscordID != "" {
		content = fmt.Sprintf("🎉 Поздравляем <@%s> с победой в розыгрыше **%s**!", res.Winner.DiscordID, prize)
	}
	b.respond(s, i, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Content: content,
			Embeds:  []*discordgo.MessageEmbed{embed},
		},
	})
}

func (b *Bot) onCommendComponent(s *discordgo.Session, i *discordgo.InteractionCreate) {
	if i.Type != discordgo.InteractionMessageComponent {
		return
	}
	customID := i.MessageComponentData().CustomID
	if !strings.HasPrefix(customID, buttonCommendMatchPrefix) && !strings.HasPrefix(customID, selectCommendMatchPrefix) {
		return
	}

	ctx, cancel := b.opContext(interactionTimeout)
	defer cancel()
	if !b.guardComponent(ctx, s, i.Interaction) {
		return
	}

	if strings.HasPrefix(customID, buttonCommendMatchPrefix) {
		matchID := parseID(strings.TrimPrefix(customID, buttonCommendMatchPrefix))
		b.handleCommendOpen(ctx, s, i.Interaction, matchID)
		return
	}
	matchID := parseID(strings.TrimPrefix(customID, selectCommendMatchPrefix))
	b.handleCommendSubmit(ctx, s, i, matchID)
}

func (b *Bot) handleCommendOpen(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction, matchID int) {
	member := interactionMember(i)
	if member == nil || member.User == nil {
		return
	}
	if matchID <= 0 {
		b.respondMessage(s, i, "⚠️ Некорректный матч.", true)
		return
	}

	match, err := b.services.Lobby.GetMatch(ctx, matchID)
	if err != nil || match == nil {
		b.respondMessage(s, i, fmt.Sprintf("⚠️ Матч #%d не найден.", matchID), true)
		return
	}

	callerPID, _, err := b.services.MatchService.GetPlayerByDiscordID(ctx, member.User.ID)
	if err != nil {
		b.respondMessage(s, i, "⚠️ Сначала привяжите профиль через `/bind`.", true)
		return
	}

	var teammates []int
	inA := containsInt(match.TeamAIDs, callerPID)
	inB := containsInt(match.TeamBIDs, callerPID)
	switch {
	case inA:
		teammates = match.TeamAIDs
	case inB:
		teammates = match.TeamBIDs
	default:
		b.respondMessage(s, i, "⚠️ Похвалить тиммейта могут только участники этого матча.", true)
		return
	}

	names, _ := b.services.MatchService.GetPlayerNamesByIDs(ctx, teammates)
	opts := make([]discordgo.SelectMenuOption, 0, len(teammates))
	for _, pid := range teammates {
		if pid == callerPID {
			continue
		}
		did, dErr := b.services.MatchService.GetDiscordIDByPlayerID(ctx, pid)
		if dErr != nil || did == "" {
			continue
		}
		label := names[pid]
		if label == "" {
			label = fmt.Sprintf("Игрок #%d", pid)
		}
		opts = append(opts, discordgo.SelectMenuOption{
			Label:       label,
			Value:       did,
			Description: fmt.Sprintf("Выдать респект (+%d %s)", application.CommendReceiverCoins, domain.CurrencyName),
			Emoji:       &discordgo.ComponentEmoji{Name: "👍"},
		})
	}

	if len(opts) == 0 {
		b.respondMessage(s, i, "ℹ️ У тиммейтов не привязан Discord (`/bind`), некому выдать респект.", true)
		return
	}

	minOne := 1
	b.respond(s, i, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Content: fmt.Sprintf(
				"👍 **Выберите тиммейта из матча #%d, которому хотите выразить респект!**\n"+
					"Ему начислится **+%d 🪙**, а вам **+%d 🪙** (%s).",
				matchID, application.CommendReceiverCoins, application.CommendSenderCoins, domain.CurrencyName,
			),
			Flags: discordgo.MessageFlagsEphemeral,
			Components: []discordgo.MessageComponent{
				discordgo.ActionsRow{Components: []discordgo.MessageComponent{
					discordgo.SelectMenu{
						MenuType:    discordgo.StringSelectMenu,
						CustomID:    fmt.Sprintf("%s%d", selectCommendMatchPrefix, matchID),
						Placeholder: "Выберите лучшего тиммейта...",
						MinValues:   &minOne,
						MaxValues:   1,
						Options:     opts,
					},
				}},
			},
		},
	})
}

func (b *Bot) handleCommendSubmit(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate, matchID int) {
	member := interactionMember(i.Interaction)
	values := i.MessageComponentData().Values
	if member == nil || member.User == nil || len(values) != 1 {
		return
	}
	toDiscordID := values[0]

	err := b.services.Activity.GiveCommend(ctx, matchID, member.User.ID, toDiscordID)
	if err != nil {
		switch {
		case errors.Is(err, application.ErrAlreadyCommended):
			b.respondMessage(s, i.Interaction, "ℹ️ Вы уже выдали респект в этом матче.", true)
		case errors.Is(err, application.ErrSelfCommend):
			b.respondMessage(s, i.Interaction, "⚠️ Нельзя похвалить самого себя.", true)
		default:
			b.respondMessage(s, i.Interaction, "⚠️ Не удалось выдать респект.", true)
		}
		return
	}

	b.respond(s, i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{
			Content: fmt.Sprintf(
				"👍 Вы похвалили <@%s> за матч #%d! Ему **+%d 🪙**, вам **+%d 🪙**.",
				toDiscordID, matchID, application.CommendReceiverCoins, application.CommendSenderCoins,
			),
			Components: []discordgo.MessageComponent{},
		},
	})
}

func (b *Bot) appendCommunityActivityField(ctx context.Context, embed *discordgo.MessageEmbed, playerID int) {
	if b.services == nil || b.services.Activity == nil || b.services.MatchService == nil {
		return
	}
	did, err := b.services.MatchService.GetDiscordIDByPlayerID(ctx, playerID)
	if err != nil || did == "" {
		return
	}
	prof, err := b.services.Activity.GetProfile(ctx, did)
	if err != nil || prof == nil {
		return
	}
	if prof.DuelWins == 0 && prof.DuelLosses == 0 && prof.QuizWins == 0 && prof.CommendsReceived == 0 {
		return
	}
	embed.Fields = append(embed.Fields, &discordgo.MessageEmbedField{
		Name: "⚔️ Активности сервера",
		Value: fmt.Sprintf(
			"Дуэли 1v1: **%dW–%dL** • 🧠 Угадано героев: **%d** • 👍 Респектов: **%d**",
			prof.DuelWins, prof.DuelLosses, prof.QuizWins, prof.CommendsReceived,
		),
		Inline: false,
	})
}

func containsInt(slice []int, target int) bool {
	for _, v := range slice {
		if v == target {
			return true
		}
	}
	return false
}
