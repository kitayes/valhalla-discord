package discord

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"blackwatch/internal/application"
	"blackwatch/internal/domain"

	"github.com/bwmarrin/discordgo"
)

const (
	draftRoleButtonPrefix = "draft_role_"
	draftPageButtonPrefix = "draft_page_"
	draftPickMenuPrefix   = "draft_pick_"
	draftUndoButtonPrefix = "draft_undo_"
	draftCancelBtnPrefix  = "draft_cancel_"

	draftPickPageSize = 25
)

type draftBoardRef struct {
	guildID   string
	channelID string
	messageID string
	at        time.Time
}

func (b *Bot) newDraftCommand() *discordgo.ApplicationCommand {
	return &discordgo.ApplicationCommand{
		Name:        "draft",
		Description: "Назначить двух капитанов и начать змейка-драфт 1-2-2-2-1 по ролям (SUDЬЯ/админы)",
		Options: []*discordgo.ApplicationCommandOption{
			{
				Type:        discordgo.ApplicationCommandOptionUser,
				Name:        "captain_a",
				Description: "Капитан команды A (из пула миксов)",
				Required:    true,
			},
			{
				Type:        discordgo.ApplicationCommandOptionUser,
				Name:        "captain_b",
				Description: "Капитан команды B (из пула миксов)",
				Required:    true,
			},
		},
	}
}

// RegisterDraftHandlers registers button and select-menu handlers for the live
// Stage captain draft.
func (b *Bot) RegisterDraftHandlers() {
	b.session.AddHandler(b.wrapRecover(b.onDraftComponent))
}

func (b *Bot) handleDraftStart(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	if !b.requireReferee(s, i) {
		return
	}

	data := i.ApplicationCommandData()
	optA, okA := commandOption(data, "captain_a")
	optB, okB := commandOption(data, "captain_b")
	if !okA || !okB {
		b.respondMessage(s, i, "⚠️ Укажите обоих капитанов: `/draft @CapA @CapB`.", true)
		return
	}

	userA := optA.UserValue(s)
	userB := optB.UserValue(s)
	if userA == nil || userB == nil {
		b.respondMessage(s, i, "⚠️ Не удалось определить пользователей капитанов.", true)
		return
	}
	if userA.ID == userB.ID {
		b.respondMessage(s, i, "⚠️ Капитаны должны быть разными игроками.", true)
		return
	}

	if b.services.Lobby.PoolSize() < teamSize*2 {
		b.respondMessage(s, i, fmt.Sprintf(
			"⚠️ Для драфта 5v5 в пуле должно быть минимум **%d** игроков (сейчас **%d**).",
			teamSize*2, b.services.Lobby.PoolSize()), true)
		return
	}

	view, err := b.services.Lobby.StartDraft(userA.ID, userB.ID)
	if err != nil {
		switch {
		case errors.Is(err, domain.ErrSameCaptain):
			b.respondMessage(s, i, "⚠️ Капитаны должны быть разными игроками.", true)
		case errors.Is(err, domain.ErrNotInLobby):
			b.respondMessage(s, i, fmt.Sprintf(
				"⚠️ Оба капитана (<@%s> и <@%s>) должны сначала нажать **«⚔️ Участвовать в миксах»** и выбрать роли.",
				userA.ID, userB.ID), true)
		default:
			b.logger.Error("draft: StartDraft failed: %v", err)
			b.respondMessage(s, i, "⚠️ Не удалось запустить драфт.", true)
		}
		return
	}

	mmrs := b.fetchDraftMMRs(ctx, view)
	roleCounts := b.services.Lobby.RoleCounts()
	embed := b.buildDraftBoardEmbed(view, mmrs, roleCounts)
	components := buildDraftBoardComponents(view, roleCounts)

	if err := s.InteractionRespond(i, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Content: fmt.Sprintf("🪙 **Монетка брошена!** Первым выбирает <@%s> *(змейка 1-2-2-2-1)*.",
				view.Sides[view.FirstPicker].Captain.DiscordID),
			Embeds:     []*discordgo.MessageEmbed{embed},
			Components: components,
		},
	}); err != nil {
		b.logger.Error("draft: failed to post board for draft #%d: %v", view.ID, err)
		_, _ = b.services.Lobby.CancelDraft(view.ID)
		return
	}

	if msg, err := s.InteractionResponse(i); err == nil && msg != nil {
		b.setDraftBoard(view.ID, draftBoardRef{
			guildID:   b.guildID(i.GuildID),
			channelID: msg.ChannelID,
			messageID: msg.ID,
			at:        time.Now(),
		})
	} else {
		b.logger.Warn("draft: could not fetch board message ref for draft #%d: %v", view.ID, err)
	}

	b.goBackground("refresh-lobby-panel", interactionTimeout, func(context.Context) {
		b.refreshLobbyPanel(s)
	})
}

func (b *Bot) onDraftComponent(s *discordgo.Session, i *discordgo.InteractionCreate) {
	if i.Type != discordgo.InteractionMessageComponent {
		return
	}

	customID := i.MessageComponentData().CustomID
	isDraft := strings.HasPrefix(customID, draftRoleButtonPrefix) ||
		strings.HasPrefix(customID, draftPageButtonPrefix) ||
		strings.HasPrefix(customID, draftPickMenuPrefix) ||
		strings.HasPrefix(customID, draftUndoButtonPrefix) ||
		strings.HasPrefix(customID, draftCancelBtnPrefix)
	if !isDraft {
		return
	}

	ctx, cancel := b.opContext(interactionTimeout)
	defer cancel()

	if !b.guardComponent(ctx, s, i.Interaction) {
		return
	}

	switch {
	case strings.HasPrefix(customID, draftRoleButtonPrefix):
		draftID, role, ok := parseDraftRoleCustomID(customID)
		if !ok {
			b.respondMessage(s, i.Interaction, "⚠️ Некорректная кнопка роли.", true)
			return
		}
		b.handleDraftRoleBrowse(ctx, s, i, draftID, role, 0, false)

	case strings.HasPrefix(customID, draftPageButtonPrefix):
		draftID, role, page, ok := parseDraftPageCustomID(customID)
		if !ok {
			b.respondMessage(s, i.Interaction, "⚠️ Некорректная страница списка.", true)
			return
		}
		b.handleDraftRoleBrowse(ctx, s, i, draftID, role, page, true)

	case strings.HasPrefix(customID, draftPickMenuPrefix):
		draftID, role, ok := parseDraftPickCustomID(customID)
		if !ok {
			b.respondMessage(s, i.Interaction, "⚠️ Некорректное меню пика.", true)
			return
		}
		b.handleDraftPick(ctx, s, i, draftID, role)

	case strings.HasPrefix(customID, draftUndoButtonPrefix):
		draftID := parseID(strings.TrimPrefix(customID, draftUndoButtonPrefix))
		b.handleDraftUndo(ctx, s, i, draftID)

	case strings.HasPrefix(customID, draftCancelBtnPrefix):
		draftID := parseID(strings.TrimPrefix(customID, draftCancelBtnPrefix))
		b.handleDraftCancel(ctx, s, i, draftID)
	}
}

func (b *Bot) handleDraftRoleBrowse(
	ctx context.Context,
	s *discordgo.Session,
	i *discordgo.InteractionCreate,
	draftID int,
	role domain.MixRole,
	page int,
	updateInPlace bool,
) {
	member := interactionMember(i.Interaction)
	if member == nil || member.User == nil {
		return
	}

	// Capture board ref if the bot restarted or missed InteractionResponse earlier.
	if !updateInPlace && i.Message != nil {
		b.ensureDraftBoard(draftID, b.guildID(i.GuildID), i.ChannelID, i.Message.ID)
	}

	view, err := b.services.Lobby.GetDraft(draftID)
	if err != nil {
		b.respondMessage(s, i.Interaction, "ℹ️ Этот драфт уже завершён или отменён.", true)
		return
	}
	if view.Complete {
		b.respondMessage(s, i.Interaction, "✅ Драфт уже завершён.", true)
		return
	}

	activeCaptain := view.Sides[view.Turn].Captain
	isRef := b.canRefereeMatches(member)
	if member.User.ID != activeCaptain.DiscordID && !isRef {
		b.respondMessage(s, i.Interaction, fmt.Sprintf(
			"⏳ Сейчас очередь <@%s> выбирать игрока!", activeCaptain.DiscordID), true)
		return
	}

	entries := b.services.Lobby.GetPoolByRole(role)
	if len(entries) == 0 {
		b.respondMessage(s, i.Interaction, fmt.Sprintf("😕 В пуле сейчас нет свободных игроков на роль %s.", role.Display()), true)
		return
	}

	ids := make([]int, len(entries))
	for idx, e := range entries {
		ids[idx] = e.Player.ID
	}
	mmrs, err := b.services.Lobby.GetPlayerMMRsBatch(ctx, ids)
	if err != nil {
		b.logger.Warn("draft: failed to fetch pool MMRs: %v", err)
		mmrs = map[int]int{}
	}
	favHeroes, err := b.services.MatchService.GetFavoriteHeroesBatch(ctx, ids)
	if err != nil {
		b.logger.Warn("draft: failed to fetch pool favorite heroes: %v", err)
		favHeroes = map[int][]string{}
	}

	sort.Slice(entries, func(a, b int) bool {
		ma, mb := mmrs[entries[a].Player.ID], mmrs[entries[b].Player.ID]
		if ma != mb {
			return ma > mb
		}
		return entries[a].Player.Name < entries[b].Player.Name
	})

	totalPages := (len(entries) + draftPickPageSize - 1) / draftPickPageSize
	if page < 0 {
		page = 0
	}
	if page >= totalPages {
		page = totalPages - 1
	}

	start := page * draftPickPageSize
	end := start + draftPickPageSize
	if end > len(entries) {
		end = len(entries)
	}

	onStage := b.stageMemberSet(b.guildID(i.GuildID))
	options := make([]discordgo.SelectMenuOption, 0, end-start)
	for _, e := range entries[start:end] {
		mmr := mmrs[e.Player.ID]
		label := fmt.Sprintf("%s — %d MMR", e.Player.Name, mmr)
		if len(label) > 100 {
			label = label[:97] + "..."
		}
		desc := domain.FormatMixRolesCompact(e.Roles)
		if onStage[e.DiscordID] {
			desc = "🎙️ " + desc
		}
		if mains := favHeroes[e.Player.ID]; len(mains) > 0 {
			desc += " · ⭐ " + strings.Join(mains, ", ")
		}
		if len(desc) > 100 {
			desc = desc[:97] + "..."
		}
		options = append(options, discordgo.SelectMenuOption{
			Label:       label,
			Value:       e.DiscordID,
			Description: desc,
		})
	}

	minOne := 1
	components := []discordgo.MessageComponent{
		discordgo.ActionsRow{
			Components: []discordgo.MessageComponent{
				discordgo.SelectMenu{
					CustomID:    fmt.Sprintf("%s%d_%s", draftPickMenuPrefix, draftID, role),
					Placeholder: fmt.Sprintf("Выберите игрока (%s)...", role.Label()),
					MinValues:   &minOne,
					MaxValues:   1,
					Options:     options,
				},
			},
		},
	}

	if totalPages > 1 {
		var nav []discordgo.MessageComponent
		if page > 0 {
			nav = append(nav, discordgo.Button{
				Label:    "⬅️ Назад",
				Style:    discordgo.SecondaryButton,
				CustomID: fmt.Sprintf("%s%d_%s_%d", draftPageButtonPrefix, draftID, role, page-1),
			})
		}
		if page+1 < totalPages {
			nav = append(nav, discordgo.Button{
				Label:    "Вперёд ➡️",
				Style:    discordgo.SecondaryButton,
				CustomID: fmt.Sprintf("%s%d_%s_%d", draftPageButtonPrefix, draftID, role, page+1),
			})
		}
		if len(nav) > 0 {
			components = append(components, discordgo.ActionsRow{Components: nav})
		}
	}

	header := fmt.Sprintf("%s **Свободные игроки (%d)** — ход #%d/%d (<@%s>)",
		role.Display(), len(entries), view.Step+1, view.TotalPicks, activeCaptain.DiscordID)
	if totalPages > 1 {
		header += fmt.Sprintf(" · стр. %d/%d", page+1, totalPages)
	}

	respType := discordgo.InteractionResponseChannelMessageWithSource
	if updateInPlace {
		respType = discordgo.InteractionResponseUpdateMessage
	}
	b.respond(s, i.Interaction, &discordgo.InteractionResponse{
		Type: respType,
		Data: &discordgo.InteractionResponseData{
			Content:    header,
			Flags:      discordgo.MessageFlagsEphemeral,
			Components: components,
		},
	})
}

func (b *Bot) handleDraftPick(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate, draftID int, role domain.MixRole) {
	member := interactionMember(i.Interaction)
	if member == nil || member.User == nil {
		return
	}
	vals := i.MessageComponentData().Values
	if len(vals) == 0 {
		return
	}
	targetDiscordID := vals[0]

	view, err := b.services.Lobby.PickPlayer(draftID, member.User.ID, targetDiscordID, role, b.canRefereeMatches(member))
	if err != nil {
		msg := "⚠️ Не удалось выбрать игрока."
		switch {
		case errors.Is(err, domain.ErrDraftNotFound):
			msg = "ℹ️ Драфт уже закрыт или отменён."
		case errors.Is(err, domain.ErrDraftComplete):
			msg = "✅ Драфт уже завершён."
		case errors.Is(err, domain.ErrNotCaptain):
			msg = "⛔ Выбирать игроков могут только капитаны драфта или судья."
		case errors.Is(err, domain.ErrNotYourTurn):
			msg = "⏳ Сейчас не ваш ход!"
		case errors.Is(err, domain.ErrNotInLobby):
			msg = "⚠️ Этот игрок уже вышел из пула или попал в другой драфт. Выберите другого."
		}
		b.respond(s, i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseUpdateMessage,
			Data: &discordgo.InteractionResponseData{
				Content:    msg,
				Components: []discordgo.MessageComponent{},
			},
		})
		return
	}

	pickedName := fmt.Sprintf("<@%s>", targetDiscordID)
	for side := range view.Sides {
		for _, p := range view.Sides[side].Picks {
			if p.DiscordID == targetDiscordID {
				pickedName = p.Player.Name
				break
			}
		}
	}

	b.respond(s, i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{
			Content:    fmt.Sprintf("✅ Выбран **%s** (%s)!", pickedName, role.Display()),
			Components: []discordgo.MessageComponent{},
		},
	})

	b.goBackground("refresh-lobby-panel", interactionTimeout, func(context.Context) {
		b.refreshLobbyPanel(s)
	})

	if !view.Complete {
		b.updateDraftBoardMessage(ctx, s, view)
		return
	}

	b.finalizeDraft(ctx, s, i.ChannelID, b.guildID(i.GuildID), view)
}

func (b *Bot) handleDraftUndo(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate, draftID int) {
	if !b.requireReferee(s, i.Interaction) {
		return
	}
	if i.Message != nil {
		b.ensureDraftBoard(draftID, b.guildID(i.GuildID), i.ChannelID, i.Message.ID)
	}

	view, err := b.services.Lobby.UndoLastPick(draftID)
	if err != nil {
		switch {
		case errors.Is(err, domain.ErrNothingToUndo):
			b.respondMessage(s, i.Interaction, "ℹ️ Пока нечего откатывать — пиков ещё не было.", true)
		case errors.Is(err, domain.ErrDraftComplete):
			b.respondMessage(s, i.Interaction, "ℹ️ Драфт уже завершён. Используйте `/cancel_match` для отмены матча.", true)
		default:
			b.respondMessage(s, i.Interaction, "ℹ️ Драфт не найден.", true)
		}
		return
	}

	mmrs := b.fetchDraftMMRs(ctx, view)
	roleCounts := b.services.Lobby.RoleCounts()
	embed := b.buildDraftBoardEmbed(view, mmrs, roleCounts)
	components := buildDraftBoardComponents(view, roleCounts)
	content := fmt.Sprintf("↩️ **Судья откатил последний пик.** Ход за <@%s>!", view.Sides[view.Turn].Captain.DiscordID)

	b.respond(s, i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{
			Content:    content,
			Embeds:     []*discordgo.MessageEmbed{embed},
			Components: components,
		},
	})

	b.goBackground("refresh-lobby-panel", interactionTimeout, func(context.Context) {
		b.refreshLobbyPanel(s)
	})
}

func (b *Bot) handleDraftCancel(ctx context.Context, s *discordgo.Session, i *discordgo.InteractionCreate, draftID int) {
	if !b.requireReferee(s, i.Interaction) {
		return
	}

	view, err := b.services.Lobby.CancelDraft(draftID)
	if err != nil {
		if errors.Is(err, domain.ErrDraftComplete) {
			b.respondMessage(s, i.Interaction, "ℹ️ Драфт уже завершён. Используйте `/cancel_match`.", true)
			return
		}
		b.respondMessage(s, i.Interaction, "ℹ️ Драфт уже отменён или завершён.", true)
		return
	}

	b.deleteDraftBoard(draftID)
	b.respond(s, i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{
			Content: fmt.Sprintf("🚫 **Драфт #%d (%s vs %s) отменён судьёй.** Все игроки возвращены в пул миксов.",
				draftID, view.Sides[0].Captain.Player.Name, view.Sides[1].Captain.Player.Name),
			Embeds:     []*discordgo.MessageEmbed{},
			Components: []discordgo.MessageComponent{},
		},
	})

	b.goBackground("refresh-lobby-panel", interactionTimeout, func(context.Context) {
		b.refreshLobbyPanel(s)
	})
}

// finalizeDraft converts a completed 10-player draft into an active LobbyMatch,
// provisions private team voice channels, opens betting + Telegram notification,
// and updates the public Stage draft board into the live match card.
func (b *Bot) finalizeDraft(ctx context.Context, s *discordgo.Session, fallbackChannelID, guildID string, view application.DraftView) {
	teamAIDs := view.TeamPlayerIDs(0)
	teamBIDs := view.TeamPlayerIDs(1)
	teamADiscord := view.TeamDiscordIDs(0)
	teamBDiscord := view.TeamDiscordIDs(1)
	teamANames := view.TeamNames(0)
	teamBNames := view.TeamNames(1)

	capA := view.Sides[0].Captain.Player
	capB := view.Sides[1].Captain.Player

	matchID, err := b.services.Lobby.CreateMatch(ctx, guildID, capA.ID, capB.ID, teamAIDs, teamBIDs)
	if err != nil {
		b.logger.Error("draft: CreateMatch failed for draft #%d: %v", view.ID, err)
		_, _ = b.services.Lobby.AbortDraft(view.ID)
		b.deleteDraftBoard(view.ID)
		b.goBackground("refresh-lobby-panel", interactionTimeout, func(context.Context) {
			b.refreshLobbyPanel(s)
		})
		if fallbackChannelID != "" {
			_, _ = s.ChannelMessageSend(fallbackChannelID,
				"⚠️ Не удалось сохранить матч после драфта — все 10 игроков возвращены в пул.")
		}
		return
	}

	_ = b.services.Lobby.FinishDraft(view.ID)
	b.setMatchPlayers(matchID, concatIDs(teamAIDs, teamBIDs))

	voiceAID, voiceBID := b.provisionMatchVoices(s, guildID, matchID, teamADiscord, teamBDiscord)

	mmrs := b.fetchDraftMMRs(ctx, view)
	streaks := b.fetchDraftStreaks(ctx)
	embed := b.buildDraftedMatchEmbed(matchID, view, mmrs, streaks, voiceAID, voiceBID)
	buttons := matchResultButtons(matchID)
	content := fmt.Sprintf("🔥 **Драфт завершён! Матч #%d создан** — удачи обеим командам!", matchID)

	ref, hasRef := b.popDraftBoard(view.ID)
	var matchMsg *discordgo.Message
	if hasRef {
		edited, editErr := s.ChannelMessageEditComplex(&discordgo.MessageEdit{
			Channel:    ref.channelID,
			ID:         ref.messageID,
			Content:    &content,
			Embeds:     &[]*discordgo.MessageEmbed{embed},
			Components: &buttons,
		})
		if editErr != nil {
			b.logger.Warn("draft: failed to edit board into match #%d card: %v", matchID, editErr)
		} else {
			matchMsg = edited
		}
	}
	if matchMsg == nil && fallbackChannelID != "" {
		sent, sendErr := s.ChannelMessageSendComplex(fallbackChannelID, &discordgo.MessageSend{
			Content:    content,
			Embeds:     []*discordgo.MessageEmbed{embed},
			Components: buttons,
		})
		if sendErr != nil {
			b.logger.Error("draft: failed to post match #%d card: %v", matchID, sendErr)
		} else {
			matchMsg = sent
		}
	}

	// Best-effort match thread for screenshot OCR/AI parsing. Stage text chats
	// may not support threads in Discord; if thread creation fails, screenshots
	// still work via the configured screenshots channel.
	if matchMsg != nil {
		threadTitle := fmt.Sprintf("Матч #%d: %s vs %s", matchID, capA.Name, capB.Name)
		if thread, err := s.MessageThreadStart(matchMsg.ChannelID, matchMsg.ID, threadTitle, 60); err == nil && thread != nil {
			allNames := append(append([]string(nil), teamANames...), teamBNames...)
			b.setThreadPlayers(thread.ID, allNames)
			if err := b.services.Lobby.SaveThreadID(ctx, matchID, thread.ID); err != nil {
				b.logger.Warn("draft: failed to persist thread %s for match #%d: %v", thread.ID, matchID, err)
			}
			_, _ = s.ChannelMessageSend(thread.ID, fmt.Sprintf(
				"📸 **Ветка матча #%d**\nПосле игры скиньте сюда скриншот таблицы результатов — бот распознает героев, KDA, MVP/SVP и предложит судье закрыть матч в 1 клик.", matchID))
		}
	}

	b.openBettingWindow(ctx, matchID)
	b.startBettingTimer(matchID)
	b.notifyTelegramMatchLive(matchID, capA.Name, capB.Name)
}

func (b *Bot) updateDraftBoardMessage(ctx context.Context, s *discordgo.Session, view application.DraftView) {
	ref, ok := b.getDraftBoard(view.ID)
	if !ok {
		return
	}
	mmrs := b.fetchDraftMMRs(ctx, view)
	roleCounts := b.services.Lobby.RoleCounts()
	embed := b.buildDraftBoardEmbed(view, mmrs, roleCounts)
	components := buildDraftBoardComponents(view, roleCounts)

	turnCap := view.Sides[view.Turn].Captain.DiscordID
	content := fmt.Sprintf("👉 **Ход #%d/%d:** выбирает <@%s>!", view.Step+1, view.TotalPicks, turnCap)
	if view.ConsecutivePicksLeft == 2 {
		content += " 🔥 *(2 пика подряд!)*"
	}

	if _, err := s.ChannelMessageEditComplex(&discordgo.MessageEdit{
		Channel:    ref.channelID,
		ID:         ref.messageID,
		Content:    &content,
		Embeds:     &[]*discordgo.MessageEmbed{embed},
		Components: &components,
	}); err != nil {
		b.logger.Warn("draft: failed to refresh board #%d: %v", view.ID, err)
	}
}

func (b *Bot) fetchDraftMMRs(ctx context.Context, view application.DraftView) map[int]int {
	ids := append(view.TeamPlayerIDs(0), view.TeamPlayerIDs(1)...)
	mmrs, err := b.services.Lobby.GetPlayerMMRsBatch(ctx, ids)
	if err != nil {
		b.logger.Warn("draft: failed to fetch MMRs for draft #%d: %v", view.ID, err)
		return map[int]int{}
	}
	return mmrs
}

func (b *Bot) buildDraftBoardEmbed(view application.DraftView, mmrs map[int]int, roleCounts map[domain.MixRole]int) *discordgo.MessageEmbed {
	firstCap := view.Sides[view.FirstPicker].Captain
	turnCap := view.Sides[view.Turn].Captain

	turnLine := fmt.Sprintf("👉 **Ход #%d/%d:** выбирает <@%s>", view.Step+1, view.TotalPicks, turnCap.DiscordID)
	if view.ConsecutivePicksLeft == 2 {
		turnLine += " — **🔥 2 пика подряд!**"
	}

	desc := fmt.Sprintf("🪙 Первым выбрала монетка: **%s** (<@%s>)\n📋 Порядок пиков: **змейка 1-2-2-2-1**\n%s",
		firstCap.Player.Name, firstCap.DiscordID, turnLine)

	teamAField, avgA := formatDraftSide(view.Sides[0], mmrs)
	teamBField, avgB := formatDraftSide(view.Sides[1], mmrs)

	poolTotal := b.services.Lobby.PoolSize()
	roleParts := make([]string, 0, 5)
	for _, r := range domain.AllMixRoles() {
		roleParts = append(roleParts, fmt.Sprintf("%s %d", r.Display(), roleCounts[r]))
	}

	return &discordgo.MessageEmbed{
		Title:       fmt.Sprintf("🎙️ Драфт микса #%d — Трибуна", view.ID),
		Description: desc,
		Color:       colorPurple,
		Fields: []*discordgo.MessageEmbedField{
			{
				Name:   fmt.Sprintf("🔵 Team A (%d/5 · ср. MMR: %d)", 1+len(view.Sides[0].Picks), avgA),
				Value:  teamAField,
				Inline: true,
			},
			{
				Name:   fmt.Sprintf("🔴 Team B (%d/5 · ср. MMR: %d)", 1+len(view.Sides[1].Picks), avgB),
				Value:  teamBField,
				Inline: true,
			},
			{
				Name:   fmt.Sprintf("🎯 Свободно в пуле: %d чел.", poolTotal),
				Value:  strings.Join(roleParts, " · "),
				Inline: false,
			},
		},
		Footer: &discordgo.MessageEmbedFooter{
			Text: "Активный капитан нажимает кнопку роли ниже, чтобы выбрать игрока",
		},
	}
}

func (b *Bot) fetchDraftStreaks(ctx context.Context) map[int]int {
	streaks, err := b.services.MatchService.GetBatchStreaks(ctx)
	if err != nil {
		b.logger.Warn("draft: failed to fetch streaks: %v", err)
		return map[int]int{}
	}
	return streaks
}

func (b *Bot) buildDraftedMatchEmbed(matchID int, view application.DraftView, mmrs, streaks map[int]int, voiceAID, voiceBID string) *discordgo.MessageEmbed {
	teamAField, avgA := formatDraftSideWithStreaks(view.Sides[0], mmrs, streaks)
	teamBField, avgB := formatDraftSideWithStreaks(view.Sides[1], mmrs, streaks)

	probA := int(math.Round(100.0 / (1.0 + math.Pow(10, float64(avgB-avgA)/400.0))))
	probB := 100 - probA

	var hypeLines []string
	hypeLines = append(hypeLines, fmt.Sprintf("⚖️ **Прогноз по MMR:** 🔵 Team A `%d%%` · 🔴 Team B `%d%%`", probA, probB))

	var bounties []string
	for side := range view.Sides {
		all := append([]application.DraftPlayer{view.Sides[side].Captain}, view.Sides[side].Picks...)
		for _, p := range all {
			if st := streaks[p.Player.ID]; st >= 5 {
				bounties = append(bounties, fmt.Sprintf("**%s** (`🔥%dW`)", p.Player.Name, st))
			}
		}
	}
	if len(bounties) > 0 {
		hypeLines = append(hypeLines, "🎯 **Охота за головами:** прерви серию "+strings.Join(bounties, ", ")+"!")
	}

	fields := []*discordgo.MessageEmbedField{
		{
			Name:   fmt.Sprintf("🔵 Team A (ср. MMR: %d)", avgA),
			Value:  teamAField,
			Inline: true,
		},
		{
			Name:   fmt.Sprintf("🔴 Team B (ср. MMR: %d)", avgB),
			Value:  teamBField,
			Inline: true,
		},
	}

	if voiceAID != "" || voiceBID != "" {
		var voiceLines []string
		if voiceAID != "" {
			voiceLines = append(voiceLines, fmt.Sprintf("🔵 Team A: <#%s>", voiceAID))
		}
		if voiceBID != "" {
			voiceLines = append(voiceLines, fmt.Sprintf("🔴 Team B: <#%s>", voiceBID))
		}
		fields = append(fields, &discordgo.MessageEmbedField{
			Name:   "🔊 Голосовые каналы команд",
			Value:  strings.Join(voiceLines, "  |  "),
			Inline: false,
		})
	}

	return &discordgo.MessageEmbed{
		Title:       fmt.Sprintf("⚔️ МАТЧ #%d — Драфт завершён!", matchID),
		Description: strings.Join(hypeLines, "\n"),
		Color:       matchEmbedColor,
		Fields:      fields,
		Footer: &discordgo.MessageEmbedFooter{
			Text: "Судья закрывает матч кнопкой победителя ниже · Голосовые каналы удалятся автоматически",
		},
	}
}

func formatDraftSide(side application.DraftSide, mmrs map[int]int) (string, int) {
	return formatDraftSideWithStreaks(side, mmrs, nil)
}

func formatDraftSideWithStreaks(side application.DraftSide, mmrs, streaks map[int]int) (string, int) {
	var sb strings.Builder
	totalMMR := mmrOrBase(mmrs, side.Captain.Player.ID)
	count := 1

	capStreak := streakSuffix(streaks[side.Captain.Player.ID])
	sb.WriteString(fmt.Sprintf("👑 **%s** — `%d` %s%s\n",
		side.Captain.Player.Name, mmrOrBase(mmrs, side.Captain.Player.ID), domain.FormatMixRolesCompact(side.Captain.Roles), capStreak))

	for _, p := range side.Picks {
		m := mmrOrBase(mmrs, p.Player.ID)
		totalMMR += m
		count++
		roleBadge := domain.FormatMixRolesCompact(p.Roles)
		if p.PickedRole != "" {
			roleBadge = p.PickedRole.Emoji()
		}
		sb.WriteString(fmt.Sprintf("• **%s** — `%d` %s%s\n", p.Player.Name, m, roleBadge, streakSuffix(streaks[p.Player.ID])))
	}

	for i := len(side.Picks); i < application.DraftPicksPerTeam; i++ {
		sb.WriteString("• *⬜ Свободный слот*\n")
	}

	return sb.String(), totalMMR / count
}

func streakSuffix(streak int) string {
	if streak >= 5 {
		return fmt.Sprintf(" 🎯%dW", streak)
	}
	if streak >= 3 {
		return fmt.Sprintf(" 🔥%dW", streak)
	}
	return ""
}

func buildDraftBoardComponents(view application.DraftView, roleCounts map[domain.MixRole]int) []discordgo.MessageComponent {
	roles := domain.AllMixRoles()
	roleButtons := make([]discordgo.MessageComponent, 0, len(roles))
	for _, r := range roles {
		cnt := roleCounts[r]
		roleButtons = append(roleButtons, discordgo.Button{
			Label:    fmt.Sprintf("%s (%d)", r.Label(), cnt),
			Style:    discordgo.PrimaryButton,
			CustomID: fmt.Sprintf("%s%d_%s", draftRoleButtonPrefix, view.ID, r),
			Emoji:    &discordgo.ComponentEmoji{Name: r.Emoji()},
			Disabled: cnt == 0,
		})
	}

	controls := []discordgo.MessageComponent{
		discordgo.Button{
			Label:    "Откатить пик (судья)",
			Style:    discordgo.SecondaryButton,
			CustomID: fmt.Sprintf("%s%d", draftUndoButtonPrefix, view.ID),
			Emoji:    &discordgo.ComponentEmoji{Name: "↩️"},
			Disabled: view.Step == 0,
		},
		discordgo.Button{
			Label:    "Отменить драфт (судья)",
			Style:    discordgo.DangerButton,
			CustomID: fmt.Sprintf("%s%d", draftCancelBtnPrefix, view.ID),
			Emoji:    &discordgo.ComponentEmoji{Name: "❌"},
		},
	}

	return []discordgo.MessageComponent{
		discordgo.ActionsRow{Components: roleButtons},
		discordgo.ActionsRow{Components: controls},
	}
}

func parseDraftRoleCustomID(customID string) (int, domain.MixRole, bool) {
	rest, ok := strings.CutPrefix(customID, draftRoleButtonPrefix)
	if !ok {
		return 0, "", false
	}
	parts := strings.SplitN(rest, "_", 2)
	if len(parts) != 2 {
		return 0, "", false
	}
	id := parseID(parts[0])
	role, ok := domain.ParseMixRole(parts[1])
	if id <= 0 || !ok {
		return 0, "", false
	}
	return id, role, true
}

func parseDraftPickCustomID(customID string) (int, domain.MixRole, bool) {
	rest, ok := strings.CutPrefix(customID, draftPickMenuPrefix)
	if !ok {
		return 0, "", false
	}
	parts := strings.SplitN(rest, "_", 2)
	if len(parts) != 2 {
		return 0, "", false
	}
	id := parseID(parts[0])
	role, ok := domain.ParseMixRole(parts[1])
	if id <= 0 || !ok {
		return 0, "", false
	}
	return id, role, true
}

func parseDraftPageCustomID(customID string) (int, domain.MixRole, int, bool) {
	rest, ok := strings.CutPrefix(customID, draftPageButtonPrefix)
	if !ok {
		return 0, "", 0, false
	}
	parts := strings.Split(rest, "_")
	if len(parts) != 3 {
		return 0, "", 0, false
	}
	id := parseID(parts[0])
	role, ok := domain.ParseMixRole(parts[1])
	page, err := strconv.Atoi(parts[2])
	if id <= 0 || !ok || err != nil || page < 0 {
		return 0, "", 0, false
	}
	return id, role, page, true
}
