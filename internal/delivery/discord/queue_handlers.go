package discord

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"blackwatch/internal/application"
	"blackwatch/internal/domain"
	"blackwatch/internal/models"

	"github.com/bwmarrin/discordgo"
)

const (
	lobbyEmbedColor = 0x9B59B6

	componentLabelJoinMix     = "Участвовать в миксах"
	componentLabelChangeRoles = "Сменить роли"
	componentLabelLeave       = "Выйти"

	// componentIDMarkActive is kept for backwards compatibility with any
	// previously posted /lobby panel messages.
	componentIDMarkActive  = "lobby_mark_active"
	componentIDJoinMix     = "lobby_join_roles"
	componentIDChangeRoles = "lobby_change_roles"
	componentIDLeave       = "lobby_leave"
	selectMenuLobbyRoles   = "lobby_roles_select"

	// create mix
	selectMenuCreateMix = "create_mix_select"
)

func (b *Bot) newLobbyCommand() *discordgo.ApplicationCommand {
	return &discordgo.ApplicationCommand{
		Name:        "lobby",
		Description: "Отправить постоянную панель пула миксов (в чат Трибуны или канал)",
	}
}

func (b *Bot) newCreateMixCommand() *discordgo.ApplicationCommand {
	return &discordgo.ApplicationCommand{
		Name:        "create_mix",
		Description: "Создать микс из активного лобби (Только SUDЬЯ/админы)",
	}
}

// RegisterQueueHandlers registers button and select-menu handlers.
func (b *Bot) RegisterQueueHandlers() {
	b.session.AddHandler(b.wrapRecover(b.onLobbyButton))
	b.session.AddHandler(b.wrapRecover(b.onLobbyRolesSelect))
	b.session.AddHandler(b.wrapRecover(b.onCreateMixSelect))
}

func (b *Bot) onLobbyButton(s *discordgo.Session, i *discordgo.InteractionCreate) {
	if i.Type != discordgo.InteractionMessageComponent {
		return
	}

	data := i.MessageComponentData()
	switch data.CustomID {
	case componentIDMarkActive, componentIDJoinMix, componentIDChangeRoles, componentIDLeave:
	default:
		return
	}

	ctx, cancel := b.opContext(interactionTimeout)
	defer cancel()

	if !b.guardComponent(ctx, s, i.Interaction) {
		return
	}

	if i.Message != nil {
		b.setLobbyPanel(i.ChannelID, i.Message.ID)
	}

	switch data.CustomID {
	case componentIDMarkActive, componentIDJoinMix:
		b.handleOpenRolePicker(ctx, s, i, false)
	case componentIDChangeRoles:
		b.handleOpenRolePicker(ctx, s, i, true)
	case componentIDLeave:
		b.handleLeaveLobby(ctx, s, i)
	}
}

// handleLobbyPost sends the live Mix Pool panel with visible Join / Change Roles / Leave buttons.
func (b *Bot) handleLobbyPost(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	if err := s.InteractionRespond(i, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Embeds:     []*discordgo.MessageEmbed{b.buildLobbyEmbed()},
			Components: b.buildLobbyComponents(),
		},
	}); err != nil {
		b.logger.Error("lobby: failed to post panel: %v", err)
		return
	}

	if msg, err := s.InteractionResponse(i); err == nil && msg != nil {
		b.setLobbyPanel(msg.ChannelID, msg.ID)
	}
}

func (b *Bot) handleOpenRolePicker(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate, changeOnly bool) {
	if !b.services.Lobby.IsOpen() {
		b.respondMessage(s, i.Interaction, "🔒 Пул миксов сейчас закрыт администратором. Ожидайте открытия.", true)
		return
	}

	member := interactionMember(i.Interaction)
	if member == nil || member.User == nil {
		return
	}
	userID := member.User.ID

	player, err := b.findPlayerByDiscordID(ctx, userID)
	if err != nil {
		b.respond(s, i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseChannelMessageWithSource,
			Data: &discordgo.InteractionResponseData{
				Content: "⚠️ Ваш Discord не привязан к профилю игрока.\n\n" +
					"Нажмите кнопку ниже и укажите свой ник в игре — тот, что показывает " +
					"таблица результатов.",
				Components: bindPromptComponents(),
				Flags:      discordgo.MessageFlagsEphemeral,
			},
		})
		return
	}

	if changeOnly && !b.services.Lobby.IsPlayerActive(player.ID) {
		b.respondMessage(s, i.Interaction, "ℹ️ Вы ещё не в пуле миксов. Нажмите **«⚔️ Участвовать в миксах»**.", true)
		return
	}

	guildID := b.guildID(i.GuildID)
	if !changeOnly && !b.isUserOnStage(guildID, userID) {
		b.respondMessage(s, i.Interaction, fmt.Sprintf(
			"🎙️ Сначала зайдите на трибуну <#%s>, а затем нажмите **«⚔️ Участвовать в миксах»**!",
			b.cfg.MixStageChannelID), true)
		return
	}

	// Pre-select the player's previous roles so re-joining is one click.
	prevRoles := b.services.Lobby.GetLastRoles(player.ID)
	options := make([]discordgo.SelectMenuOption, 0, 5)
	for _, r := range domain.AllMixRoles() {
		options = append(options, discordgo.SelectMenuOption{
			Label:   r.Label(),
			Value:   string(r),
			Emoji:   &discordgo.ComponentEmoji{Name: r.Emoji()},
			Default: domain.HasMixRole(prevRoles, r),
		})
	}

	minOne := 1
	prompt := "🎯 **Выберите ваши роли для миксов** *(можно от 1 до всех 5 — «Филл»)*:"
	if changeOnly || b.services.Lobby.IsPlayerActive(player.ID) {
		prompt = "🔄 **Обновите роли** *(и одновременно подтвердите активность)*:"
	}

	b.respond(s, i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Content: prompt,
			Flags:   discordgo.MessageFlagsEphemeral,
			Components: []discordgo.MessageComponent{
				discordgo.ActionsRow{
					Components: []discordgo.MessageComponent{
						discordgo.SelectMenu{
							CustomID:    selectMenuLobbyRoles,
							Placeholder: "Выберите от 1 до 5 ролей...",
							MinValues:   &minOne,
							MaxValues:   len(options),
							Options:     options,
						},
					},
				},
			},
		},
	})
}

func (b *Bot) onLobbyRolesSelect(s *discordgo.Session, i *discordgo.InteractionCreate) {
	if i.Type != discordgo.InteractionMessageComponent {
		return
	}
	data := i.MessageComponentData()
	if data.CustomID != selectMenuLobbyRoles {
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
	username := member.User.Username

	player, err := b.findPlayerByDiscordID(ctx, userID)
	if err != nil {
		b.respondMessage(s, i.Interaction, "⚠️ Ваш Discord не привязан к профилю. Используйте `/bind`.", true)
		return
	}

	roles := make([]domain.MixRole, 0, len(data.Values))
	for _, raw := range data.Values {
		if r, ok := domain.ParseMixRole(raw); ok {
			roles = append(roles, r)
		}
	}
	roles = domain.NormalizeMixRoles(roles)
	if len(roles) == 0 {
		b.respondMessage(s, i.Interaction, "⚠️ Выберите хотя бы одну роль.", true)
		return
	}

	guildID := b.guildID(i.GuildID)
	alreadyIn := b.services.Lobby.IsPlayerActive(player.ID)
	if !alreadyIn && !b.isUserOnStage(guildID, userID) {
		b.respond(s, i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseUpdateMessage,
			Data: &discordgo.InteractionResponseData{
				Content: fmt.Sprintf(
					"🎙️ Вы вышли с трибуны! Зайдите в <#%s> и повторите вход.",
					b.cfg.MixStageChannelID),
				Components: []discordgo.MessageComponent{},
			},
		})
		return
	}

	var reply string
	if alreadyIn {
		if err := b.services.Lobby.UpdatePlayerRoles(player.ID, roles); err != nil {
			b.logger.Warn("lobby: role update failed for %s (ID: %d): %v", username, player.ID, err)
			reply = "⚠️ Не удалось обновить роли. Попробуйте ещё раз."
		} else {
			reply = fmt.Sprintf("✅ Роли обновлены: **%s** (активность подтверждена).", domain.FormatMixRolesText(roles))
		}
	} else {
		_, joinErr := b.services.Lobby.TryAddPlayerWithRoles(ctx, player, userID, roles)
		if errors.Is(joinErr, domain.ErrAlreadyQueued) {
			_ = b.services.Lobby.UpdatePlayerRoles(player.ID, roles)
			reply = fmt.Sprintf("✅ Вы уже в пуле! Роли обновлены: **%s**.", domain.FormatMixRolesText(roles))
		} else if joinErr != nil {
			b.logger.Warn("lobby: %s (ID: %d) refused: %v", username, player.ID, joinErr)
			reply = joinMessage(joinErr)
		} else {
			reply = fmt.Sprintf("✅ **%s**, вы в пуле миксов!\n🎯 Роли: **%s**\n🎙️ Ожидайте назначения капитанов и драфта на трибуне.",
				player.Name, domain.FormatMixRolesText(roles))
		}
	}

	b.respond(s, i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{
			Content:    reply,
			Components: []discordgo.MessageComponent{},
		},
	})

	b.goBackground("refresh-lobby-panel", interactionTimeout, func(context.Context) {
		b.refreshLobbyPanel(s)
	})
}

// followupEphemeral sends a private follow-up after an interaction has already
// been acknowledged.
func (b *Bot) followupEphemeral(s *discordgo.Session, i *discordgo.Interaction, content string) {
	if _, err := s.FollowupMessageCreate(i, true, &discordgo.WebhookParams{
		Content: truncateMessage(content),
		Flags:   discordgo.MessageFlagsEphemeral,
	}); err != nil {
		b.logger.Error("discord: failed to send follow-up for %q: %v", interactionLabel(i), err)
	}
}

// joinMessage renders a queue refusal for the user.
func joinMessage(err error) string {
	var banned *application.QueueBanError
	switch {
	case errors.As(err, &banned):
		return fmt.Sprintf("⛔ Вы заблокированы в очереди до %s. Причина: %s",
			banned.Until.Format("02.01.2006 15:04"), banned.Reason)
	case errors.Is(err, domain.ErrLobbyClosed):
		return "🔒 Пул миксов закрыт. Дождитесь открытия следующей сессии."
	case errors.Is(err, domain.ErrInActiveDraft):
		return "⚔️ Вы сейчас участвуете в активном драфте."
	case errors.Is(err, domain.ErrInvalidRoles):
		return "⚠️ Выберите хотя бы одну роль."
	default:
		return "⚠️ Не удалось войти в пул миксов. Попробуйте ещё раз через минуту."
	}
}

func (b *Bot) handleLeaveLobby(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate) {
	member := interactionMember(i.Interaction)
	if member == nil || member.User == nil {
		return
	}

	player, err := b.findPlayerByDiscordID(ctx, member.User.ID)
	if err == nil {
		b.services.Lobby.RemovePlayer(player.ID)
	}

	b.respond(s, i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{
			Embeds:     []*discordgo.MessageEmbed{b.buildLobbyEmbed()},
			Components: b.buildLobbyComponents(),
		},
	})
}

// refreshLobbyPanel updates the tracked permanent Mix Pool panel message in-place.
func (b *Bot) refreshLobbyPanel(s *discordgo.Session) {
	if s == nil {
		return
	}
	channelID, messageID := b.getLobbyPanel()
	if channelID == "" || messageID == "" {
		return
	}
	embeds := []*discordgo.MessageEmbed{b.buildLobbyEmbed()}
	components := b.buildLobbyComponents()
	if _, err := s.ChannelMessageEditComplex(&discordgo.MessageEdit{
		Channel:    channelID,
		ID:         messageID,
		Embeds:     &embeds,
		Components: &components,
	}); err != nil {
		b.logger.Warn("lobby: failed to refresh panel message %s/%s: %v", channelID, messageID, err)
	}
}

// handleCreateMix sends the caller a select menu with active players.
func (b *Bot) handleCreateMix(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	if !b.requireReferee(s, i) {
		return
	}
	activePlayers := b.services.Lobby.GetActivePlayers()
	if len(activePlayers) < 2 {
		b.respondMessage(s, i, "Недостаточно активных игроков для создания микса (минимум 2).", true)
		return
	}

	sort.Slice(activePlayers, func(a, b int) bool {
		return activePlayers[a].ID < activePlayers[b].ID
	})
	if len(activePlayers) > draftPickPageSize {
		activePlayers = activePlayers[:draftPickPageSize]
	}

	var options []discordgo.SelectMenuOption
	for _, p := range activePlayers {
		options = append(options, discordgo.SelectMenuOption{
			Label: p.Name,
			Value: fmt.Sprintf("%d", p.ID),
		})
	}

	minValues := 2
	maxValues := len(activePlayers)
	if maxValues > 10 {
		maxValues = 10
	}

	b.respond(s, i, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Content: fmt.Sprintf("Выберите игроков для микса (от %d до %d):", minValues, maxValues),
			Flags:   discordgo.MessageFlagsEphemeral,
			Components: []discordgo.MessageComponent{
				discordgo.ActionsRow{
					Components: []discordgo.MessageComponent{
						discordgo.SelectMenu{
							CustomID:    selectMenuCreateMix,
							Placeholder: "Выберите игроков...",
							MinValues:   &minValues,
							MaxValues:   maxValues,
							Options:     options,
						},
					},
				},
			},
		},
	})
}

func (b *Bot) onCreateMixSelect(s *discordgo.Session, i *discordgo.InteractionCreate) {
	if i.Type != discordgo.InteractionMessageComponent {
		return
	}

	data := i.MessageComponentData()
	if data.CustomID != selectMenuCreateMix {
		return
	}

	ctx, cancel := b.opContext(interactionTimeout)
	defer cancel()

	if !b.guardComponent(ctx, s, i.Interaction) {
		return
	}
	if !b.requireReferee(s, i.Interaction) {
		return
	}

	selectedIDs := data.Values
	if len(selectedIDs) == 0 {
		return
	}

	playerIDs := make([]int, 0, len(selectedIDs))
	for _, val := range selectedIDs {
		id := parseID(val)
		if id == 0 {
			b.logger.Error("mix: malformed player id %q in select menu", val)
			b.respondMessage(s, i.Interaction, "⚠️ Некорректный выбор игроков. Повторите команду.", true)
			return
		}
		playerIDs = append(playerIDs, id)
	}

	nameMap, err := b.services.MatchService.GetPlayerNamesByIDs(ctx, playerIDs)
	if err != nil {
		b.logger.Error("mix: failed to resolve player names: %v", err)
		b.respondMessage(s, i.Interaction, "⚠️ Не удалось получить список игроков. Попробуйте ещё раз.", true)
		return
	}
	playerNames := make([]string, 0, len(playerIDs))
	for _, id := range playerIDs {
		if name, ok := nameMap[id]; ok {
			playerNames = append(playerNames, name)
		}
	}

	signature := fmt.Sprintf("MIX-%s", strings.Join(selectedIDs, "-"))
	mixTitle := fmt.Sprintf("Микс %s", strings.Join(playerNames, ", "))

	thread, err := s.MessageThreadStart(i.ChannelID, i.Message.ID, mixTitle, 60)
	if err != nil {
		b.logger.Warn("mix: failed to create thread: %v", err)
		b.respond(s, i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseChannelMessageWithSource,
			Data: &discordgo.InteractionResponseData{
				Content: fmt.Sprintf("✅ **Микс создан!**\n\n🗡️ Сигнатура: `%s`\n👥 Игроки: %s\n\n📸 Капитаны, скиньте скриншот результата в этот канал после игры, я его обработаю.",
					signature, strings.Join(playerNames, ", ")),
			},
		})
		return
	}

	_, err = s.ChannelMessageSend(thread.ID, fmt.Sprintf(
		"✅ **Микс создан!**\n\n🗡️ Сигнатура: `%s`\n👥 Игроки: %s\n\n📸 Капитаны, скиньте скриншот результата **в эту ветку** после игры, я его обработаю.",
		signature, strings.Join(playerNames, ", "),
	))
	if err != nil {
		b.logger.Warn("mix: failed to send thread message: %v", err)
	}

	b.respond(s, i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Content: fmt.Sprintf("✅ **Микс создан!**\n\n📁 Ветка: <#%s>\n👥 Игроки: %s\n\n📸 Скидывайте скриншоты в созданную ветку.",
				thread.ID, strings.Join(playerNames, ", ")),
			Flags: discordgo.MessageFlagsEphemeral,
		},
	})

	b.logger.Info("mix: thread %s created for signature %s", thread.ID, signature)
	b.setThreadPlayers(thread.ID, playerNames)
}

func (b *Bot) buildLobbyEmbed() *discordgo.MessageEmbed {
	isOpen := b.services.Lobby.IsOpen()
	entries := b.services.Lobby.GetPoolEntries()
	roleCounts := b.services.Lobby.RoleCounts()

	var onStage map[string]bool
	if b.cfg != nil && b.cfg.GuildID != "" {
		onStage = b.stageMemberSet(b.cfg.GuildID)
	}

	var sb strings.Builder
	if !isOpen {
		sb.WriteString("🔒 **Пул миксов закрыт.** Ожидайте объявления судьи.\n")
	} else {
		if b.cfg != nil && b.cfg.MixStageChannelID != "" {
			sb.WriteString(fmt.Sprintf("🎙️ **Трибуна миксов:** <#%s>\n", b.cfg.MixStageChannelID))
		}
		sb.WriteString("Жмите **«⚔️ Участвовать в миксах»**, выбирайте свои роли (от 1 до всех 5) — судья назначит капитанов для змейка-драфта `1-2-2-2-1`.\n\n")
	}

	roleParts := make([]string, 0, 5)
	for _, r := range domain.AllMixRoles() {
		roleParts = append(roleParts, fmt.Sprintf("%s **%d**", r.Display(), roleCounts[r]))
	}
	sb.WriteString(fmt.Sprintf("**В пуле: %d чел.** *(без лимита)*\n", len(entries)))
	sb.WriteString(strings.Join(roleParts, " · "))
	sb.WriteString("\n\n")

	if len(entries) == 0 {
		sb.WriteString("*Пока никого нет — будь первым!*")
	} else {
		const maxShown = 40
		shown := len(entries)
		if shown > maxShown {
			shown = maxShown
		}
		for idx := 0; idx < shown; idx++ {
			e := entries[idx]
			stageMark := ""
			if onStage[e.DiscordID] {
				stageMark = " 🎙️"
			}
			sb.WriteString(fmt.Sprintf("%d. **%s**%s — %s\n",
				idx+1, e.Player.Name, stageMark, domain.FormatMixRolesCompact(e.Roles)))
		}
		if len(entries) > maxShown {
			sb.WriteString(fmt.Sprintf("\n*… и ещё %d игроков в пуле*", len(entries)-maxShown))
		}
	}

	color := lobbyEmbedColor
	if !isOpen {
		color = colorGray
	}

	return &discordgo.MessageEmbed{
		Title:       "⚔️ Пул миксов — Трибуна",
		Description: sb.String(),
		Color:       color,
		Footer: &discordgo.MessageEmbedFooter{
			Text: "Valhalla Mixes · Судья запускает драфт командой /draft @CapA @CapB",
		},
	}
}

func (b *Bot) buildLobbyComponents() []discordgo.MessageComponent {
	isOpen := b.services.Lobby.IsOpen()

	joinStyle := discordgo.SuccessButton
	changeStyle := discordgo.SecondaryButton
	leaveStyle := discordgo.DangerButton
	if !isOpen {
		joinStyle = discordgo.SecondaryButton
		leaveStyle = discordgo.SecondaryButton
	}

	return []discordgo.MessageComponent{
		discordgo.ActionsRow{
			Components: []discordgo.MessageComponent{
				discordgo.Button{
					Label:    componentLabelJoinMix,
					Style:    joinStyle,
					CustomID: componentIDJoinMix,
					Emoji:    &discordgo.ComponentEmoji{Name: "⚔️"},
					Disabled: !isOpen,
				},
				discordgo.Button{
					Label:    componentLabelChangeRoles,
					Style:    changeStyle,
					CustomID: componentIDChangeRoles,
					Emoji:    &discordgo.ComponentEmoji{Name: "🔄"},
					Disabled: !isOpen,
				},
				discordgo.Button{
					Label:    componentLabelLeave,
					Style:    leaveStyle,
					CustomID: componentIDLeave,
					Emoji:    &discordgo.ComponentEmoji{Name: "🚪"},
					Disabled: !isOpen,
				},
			},
		},
	}
}

// =====================================================================
// Admin Lobby Management Commands
// =====================================================================

func (b *Bot) handleLobbyKick(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	id := int(i.ApplicationCommandData().Options[0].IntValue())
	name, err := b.services.MatchService.GetPlayerNameByID(ctx, id)
	if err != nil {
		b.logger.Warn("lobby: cannot resolve name for player %d: %v", id, err)
		name = fmt.Sprintf("ID:%d", id)
	}
	if !b.services.Lobby.RemovePlayer(id) {
		b.respondMessage(s, i, fmt.Sprintf("ℹ️ Игрока **%s** не было в пуле.", name), true)
		return
	}
	b.respondMessage(s, i, fmt.Sprintf("👢 Игрок **%s** кикнут из пула миксов.", name), false)
	b.goBackground("refresh-lobby-panel", interactionTimeout, func(context.Context) {
		b.refreshLobbyPanel(s)
	})
}

func (b *Bot) handleLobbyClose(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	b.services.Lobby.CloseLobby()
	b.respondMessage(s, i, "🔒 Пул миксов закрыт. Кнопки входа отключены.", false)
	b.goBackground("refresh-lobby-panel", interactionTimeout, func(context.Context) {
		b.refreshLobbyPanel(s)
	})
}

func (b *Bot) handleLobbyOpen(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	b.services.Lobby.OpenLobby()
	b.respondMessage(s, i, "🔓 Пул миксов открыт. Игроки могут записываться и выбирать роли.", false)
	b.goBackground("refresh-lobby-panel", interactionTimeout, func(context.Context) {
		b.refreshLobbyPanel(s)
	})
}

func (b *Bot) handleLobbyClear(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	b.services.Lobby.ClearAll()
	b.respondMessage(s, i, "🧹 Пул миксов полностью очищен.", false)
	b.goBackground("refresh-lobby-panel", interactionTimeout, func(context.Context) {
		b.refreshLobbyPanel(s)
	})
}

func (b *Bot) handleLobbyStatus(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	activePlayers := b.services.Lobby.GetActivePlayers()
	playerIDs := make([]int, len(activePlayers))
	for idx, p := range activePlayers {
		playerIDs[idx] = p.ID
	}
	mmrMap, err := b.services.Lobby.GetPlayerMMRsBatch(ctx, playerIDs)
	if err != nil {
		b.respondMessage(s, i, "Ошибка получения MMR: "+err.Error(), true)
		return
	}
	status := b.services.Lobby.GetStatusDetail(mmrMap)
	b.respondMessage(s, i, status, false)
}

func (b *Bot) handleQueueBan(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	opts := i.ApplicationCommandData().Options
	playerID := int(opts[0].IntValue())
	durationStr := opts[1].StringValue()
	reason := "Нарушение правил"
	if len(opts) > 2 {
		reason = opts[2].StringValue()
	}

	duration, err := parseDuration(durationStr)
	if err != nil {
		b.respondMessage(s, i, "Неверный формат. Используйте: 1h, 12h, 24h, 7d, 30d (максимум 365d).", true)
		return
	}

	discordID, err := b.services.MatchService.GetDiscordIDByPlayerID(ctx, playerID)
	if err != nil {
		if errors.Is(err, domain.ErrPlayerNotFound) || errors.Is(err, domain.ErrDiscordNotLinked) {
			b.respondMessage(s, i, "Игрок не найден или не привязан к Discord (`/bind_player <ID> <@user>`).", true)
			return
		}
		b.logger.Error("queue_ban: failed to resolve discord id for player %d: %v", playerID, err)
		b.respondMessage(s, i, "⚠️ Ошибка обращения к базе. Повторите позже.", true)
		return
	}

	name, err := b.services.MatchService.GetPlayerNameByID(ctx, playerID)
	if err != nil {
		b.logger.Warn("queue_ban: cannot resolve name for player %d: %v", playerID, err)
		name = fmt.Sprintf("ID:%d", playerID)
	}

	if err := b.services.Lobby.QueueBan(ctx, discordID, reason, duration); err != nil {
		b.logger.Error("queue_ban: failed to ban player %d: %v", playerID, err)
		b.respondMessage(s, i, "⚠️ Не удалось выдать бан. Повторите позже.", true)
		return
	}

	b.logger.Info("queue_ban: player %s (ID: %d, discord %s) banned for %s: %s", name, playerID, discordID, duration, reason)
	b.respondMessage(s, i, fmt.Sprintf("⛔ Игрок **%s** забанен в очереди на %s. Причина: %s", name, durationStr, reason), false)
}

const maxQueueBanDuration = 365 * 24 * time.Hour

func parseDuration(s string) (time.Duration, error) {
	s = strings.ToLower(strings.TrimSpace(s))

	var d time.Duration
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil {
			return 0, fmt.Errorf("invalid day count %q: %w", days, err)
		}
		d = time.Duration(n) * 24 * time.Hour
	} else {
		parsed, err := time.ParseDuration(s)
		if err != nil {
			return 0, err
		}
		d = parsed
	}

	if d <= 0 {
		return 0, fmt.Errorf("ban duration must be positive, got %s", d)
	}
	if d > maxQueueBanDuration {
		return 0, fmt.Errorf("ban duration %s exceeds the %s maximum", d, maxQueueBanDuration)
	}
	return d, nil
}

// findPlayerByDiscordID looks up a player by discord_id in the database.
func (b *Bot) findPlayerByDiscordID(ctx context.Context, discordID string) (models.Player, error) {
	id, name, err := b.services.MatchService.GetPlayerByDiscordID(ctx, discordID)
	if err != nil {
		return models.Player{}, fmt.Errorf("player not found for discord id %s", discordID)
	}
	return models.Player{ID: id, Name: name}, nil
}
