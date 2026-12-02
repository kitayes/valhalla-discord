package discord

import (
	"context"
	"fmt"
	"strings"

	"blackwatch/internal/models"

	"github.com/bwmarrin/discordgo"
)

const (
	buttonMatchRoomPrefix = "match_room_btn_"
	modalMatchRoomPrefix  = "match_room_modal_"
	inputMatchRoomID      = "match_room_id"
	inputMatchRoomPass    = "match_room_pass"
)

// RegisterRoomHandlers wires the "🎮 Указать Room ID" button on active match cards.
func (b *Bot) RegisterRoomHandlers() {
	b.session.AddHandler(b.wrapRecover(b.onMatchRoomButton))
}

func (b *Bot) onMatchRoomButton(s *discordgo.Session, i *discordgo.InteractionCreate) {
	if i.Type != discordgo.InteractionMessageComponent {
		return
	}
	customID := i.MessageComponentData().CustomID
	if !strings.HasPrefix(customID, buttonMatchRoomPrefix) {
		return
	}

	ctx, cancel := b.opContext(interactionTimeout)
	defer cancel()

	if !b.guardComponent(ctx, s, i.Interaction) {
		return
	}

	matchID := parseID(strings.TrimPrefix(customID, buttonMatchRoomPrefix))
	if matchID <= 0 {
		b.respondMessage(s, i.Interaction, "⚠️ Некорректная кнопка комнаты.", true)
		return
	}

	member := interactionMember(i.Interaction)
	if member == nil || member.User == nil {
		return
	}

	match, err := b.services.Lobby.GetMatch(ctx, matchID)
	if err != nil || match == nil {
		b.respondMessage(s, i.Interaction, fmt.Sprintf("⚠️ Матч #%d не найден.", matchID), true)
		return
	}
	if match.Status != models.LobbyMatchStatusActive {
		b.respondMessage(s, i.Interaction, fmt.Sprintf("ℹ️ Матч #%d уже завершён.", matchID), true)
		return
	}

	if !b.canSetRoomID(ctx, member, match) {
		b.respondMessage(s, i.Interaction, "⛔ Указать Room ID могут только капитаны команд или судья.", true)
		return
	}

	b.respond(s, i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseModal,
		Data: &discordgo.InteractionResponseData{
			CustomID: fmt.Sprintf("%s%d", modalMatchRoomPrefix, matchID),
			Title:    fmt.Sprintf("Комната MLBB — Матч #%d", matchID),
			Components: []discordgo.MessageComponent{
				discordgo.ActionsRow{Components: []discordgo.MessageComponent{
					discordgo.TextInput{
						CustomID:    inputMatchRoomID,
						Label:       "Room ID (номер комнаты MLBB)",
						Style:       discordgo.TextInputShort,
						Placeholder: "Например: 12345678",
						Required:    true,
						MaxLength:   32,
					},
				}},
				discordgo.ActionsRow{Components: []discordgo.MessageComponent{
					discordgo.TextInput{
						CustomID:    inputMatchRoomPass,
						Label:       "Пароль комнаты (если есть)",
						Style:       discordgo.TextInputShort,
						Placeholder: "Оставьте пустым, если без пароля",
						Required:    false,
						MaxLength:   32,
					},
				}},
			},
		},
	})
}

func (b *Bot) canSetRoomID(ctx context.Context, member *discordgo.Member, match *models.LobbyMatch) bool {
	if b.canRefereeMatches(member) {
		return true
	}
	player, err := b.findPlayerByDiscordID(ctx, member.User.ID)
	if err != nil {
		return false
	}
	return player.ID == match.CaptainAID || player.ID == match.CaptainBID
}

// handleRoomModalSubmit processes a submitted Room ID modal, announces the code
// cleanly, and pings all 10 match players in the channel and match thread.
func (b *Bot) handleRoomModalSubmit(s *discordgo.Session, i *discordgo.InteractionCreate) {
	data := i.ModalSubmitData()
	matchID := parseID(strings.TrimPrefix(data.CustomID, modalMatchRoomPrefix))
	if matchID <= 0 {
		b.respondMessage(s, i.Interaction, "⚠️ Некорректный идентификатор матча.", true)
		return
	}

	member := interactionMember(i.Interaction)
	if member == nil || member.User == nil {
		return
	}

	roomID := strings.TrimSpace(modalValue(data, inputMatchRoomID))
	roomPass := strings.TrimSpace(modalValue(data, inputMatchRoomPass))
	if roomID == "" {
		b.respondMessage(s, i.Interaction, "⚠️ Укажите номер комнаты (Room ID).", true)
		return
	}

	ctx, cancel := b.opContext(interactionTimeout)
	defer cancel()

	match, err := b.services.Lobby.GetMatch(ctx, matchID)
	if err != nil || match == nil {
		b.respondMessage(s, i.Interaction, fmt.Sprintf("⚠️ Матч #%d не найден.", matchID), true)
		return
	}
	if match.Status != models.LobbyMatchStatusActive {
		b.respondMessage(s, i.Interaction, fmt.Sprintf("ℹ️ Матч #%d уже завершён.", matchID), true)
		return
	}
	if !b.canSetRoomID(ctx, member, match) {
		b.respondMessage(s, i.Interaction, "⛔ Указать Room ID могут только капитаны команд или судья.", true)
		return
	}

	allIDs := concatIDs(match.TeamAIDs, match.TeamBIDs)
	mentions := make([]string, 0, len(allIDs))
	for _, pid := range allIDs {
		if did, err := b.services.MatchService.GetDiscordIDByPlayerID(ctx, pid); err == nil && did != "" {
			mentions = append(mentions, fmt.Sprintf("<@%s>", did))
		}
	}

	passLine := ""
	if roomPass != "" {
		passLine = fmt.Sprintf("\n🔐 **Пароль:** `%s`", roomPass)
	}

	embed := &discordgo.MessageEmbed{
		Title: fmt.Sprintf("🎮 Комната MLBB готова — Матч #%d", matchID),
		Description: fmt.Sprintf(
			"🔑 **Room ID:** `%s`%s\n👤 Создал: <@%s>\n\nЗалетайте в лобби! После игры скиньте скриншот итогов в ветку матча.",
			roomID, passLine, member.User.ID,
		),
		Color: colorGreen,
	}

	pingLine := strings.Join(mentions, " ")
	b.respond(s, i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Content: pingLine,
			Embeds:  []*discordgo.MessageEmbed{embed},
		},
	})

	// Mirror into the match thread if the Room ID was submitted from outside it.
	if match.ThreadID != "" && match.ThreadID != i.ChannelID {
		if _, err := s.ChannelMessageSendComplex(match.ThreadID, &discordgo.MessageSend{
			Content: pingLine,
			Embeds:  []*discordgo.MessageEmbed{embed},
		}); err != nil {
			b.logger.Warn("room: failed to mirror room ID to thread %s: %v", match.ThreadID, err)
		}
	}

	b.logger.Info("room: match #%d Room ID %q published by %s", matchID, roomID, member.User.ID)
}
