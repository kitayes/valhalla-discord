package discord

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"blackwatch/internal/application"
	"blackwatch/internal/domain"

	"github.com/bwmarrin/discordgo"
)

const (
	lfgRoleBtnPrefix = "lfg_role_"
	lfgLeavePrefix   = "lfg_leave_"
	lfgClosePrefix   = "lfg_close_"
)

func (b *Bot) newLFGCommand() *discordgo.ApplicationCommand {
	return &discordgo.ApplicationCommand{
		Name:        "lfg",
		Description: "Собрать сбалансированное по ролям пати в ранг MLBB (Трио или Фулл 5)",
		Options: []*discordgo.ApplicationCommandOption{
			{
				Type:        discordgo.ApplicationCommandOptionString,
				Name:        "format",
				Description: "Размер пати",
				Required:    true,
				Choices: []*discordgo.ApplicationCommandOptionChoice{
					{Name: "Фулл 5 (все 5 линий)", Value: "5"},
					{Name: "Трио (3 разные роли)", Value: "3"},
				},
			},
			{
				Type:        discordgo.ApplicationCommandOptionString,
				Name:        "my_role",
				Description: "Ваша роль в этом пати",
				Required:    true,
				Choices: []*discordgo.ApplicationCommandOptionChoice{
					{Name: "🌲 Лес", Value: string(domain.RoleJungle)},
					{Name: "🏹 Голд", Value: string(domain.RoleGold)},
					{Name: "🔮 Мид", Value: string(domain.RoleMid)},
					{Name: "⚔️ Эксп", Value: string(domain.RoleEXP)},
					{Name: "🛡️ Роум", Value: string(domain.RoleRoam)},
				},
			},
			{
				Type:        discordgo.ApplicationCommandOptionString,
				Name:        "rank",
				Description: "Желаемый ранг MLBB",
				Required:    false,
				Choices: []*discordgo.ApplicationCommandOptionChoice{
					{Name: "Любой ранг", Value: "Любой ранг"},
					{Name: "Эпик / Легенда", Value: "Эпик / Легенда"},
					{Name: "Мифик (0–24★)", Value: "Мифик"},
					{Name: "Мифическая Честь (25–49★)", Value: "Миф. Честь"},
					{Name: "Мифическая Слава (50–99★)", Value: "Миф. Слава"},
					{Name: "Бессмертный (100+★)", Value: "Бессмертный"},
				},
			},
			{
				Type:        discordgo.ApplicationCommandOptionString,
				Name:        "note",
				Description: "Комментарий (например: «на винстрик, с микро»)",
				Required:    false,
			},
		},
	}
}

func (b *Bot) RegisterLFGHandlers() {
	b.session.AddHandler(b.wrapRecover(b.onLFGComponent))
}

func (b *Bot) handleLFG(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	member := interactionMember(i)
	if member == nil || member.User == nil {
		return
	}

	data := i.ApplicationCommandData()
	fmtOpt, okFmt := commandOption(data, "format")
	roleOpt, okRole := commandOption(data, "my_role")
	if !okFmt || !okRole {
		b.respondMessage(s, i, "⚠️ Укажите формат и вашу роль.", true)
		return
	}

	targetSize, _ := strconv.Atoi(fmtOpt.StringValue())
	if targetSize != 3 {
		targetSize = 5
	}
	myRole, ok := domain.ParseMixRole(roleOpt.StringValue())
	if !ok {
		b.respondMessage(s, i, "⚠️ Неизвестная роль.", true)
		return
	}

	rankLabel := "Любой ранг"
	if rOpt, exists := commandOption(data, "rank"); exists {
		rankLabel = rOpt.StringValue()
	}
	note := ""
	if nOpt, exists := commandOption(data, "note"); exists {
		note = strings.TrimSpace(nOpt.StringValue())
	}

	party, err := b.services.Activity.CreateLFG(
		b.guildID(i.GuildID),
		i.ChannelID,
		member.User.ID,
		displayName(member),
		targetSize,
		myRole,
		rankLabel,
		note,
	)
	if err != nil {
		b.respondMessage(s, i, "⚠️ Не удалось создать поиск пати.", true)
		return
	}

	b.respond(s, i, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Embeds:     []*discordgo.MessageEmbed{buildLFGEmbed(*party)},
			Components: buildLFGComponents(*party),
		},
	})
}

func (b *Bot) onLFGComponent(s *discordgo.Session, i *discordgo.InteractionCreate) {
	if i.Type != discordgo.InteractionMessageComponent {
		return
	}
	customID := i.MessageComponentData().CustomID
	isLFG := strings.HasPrefix(customID, lfgRoleBtnPrefix) ||
		strings.HasPrefix(customID, lfgLeavePrefix) ||
		strings.HasPrefix(customID, lfgClosePrefix)
	if !isLFG {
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
	case strings.HasPrefix(customID, lfgRoleBtnPrefix):
		partyID, role, ok := parseLFGRoleCustomID(customID)
		if !ok {
			b.respondMessage(s, i.Interaction, "⚠️ Некорректная кнопка роли.", true)
			return
		}
		party, becameFull, err := b.services.Activity.JoinLFG(partyID, userID, displayName(member), role)
		if err != nil {
			switch {
			case errors.Is(err, application.ErrLFGRoleTaken):
				b.respondMessage(s, i.Interaction, fmt.Sprintf("⚠️ Роль %s уже занята! Выберите свободную линию.", role.Display()), true)
			case errors.Is(err, application.ErrLFGFull):
				b.respondMessage(s, i.Interaction, "ℹ️ Пати уже полностью собрано.", true)
			default:
				b.respondMessage(s, i.Interaction, "ℹ️ Этот поиск пати уже закрыт.", true)
			}
			return
		}

		// When the party fills up, provision a private temporary voice channel automatically.
		if becameFull && party.VoiceID == "" && b.autoVoiceEnabled() {
			voiceID := b.provisionPartyVoice(s, party.GuildID, party.ID, party.TargetSize, party.MemberDiscordIDs())
			if voiceID != "" {
				b.services.Activity.SetLFGVoiceChannel(party.ID, voiceID)
				party.VoiceID = voiceID
			}
		}

		content := ""
		if party.IsFull() {
			mentions := make([]string, 0, len(party.Members))
			for _, uid := range party.MemberDiscordIDs() {
				mentions = append(mentions, fmt.Sprintf("<@%s>", uid))
			}
			content = "🔥 **Пати собрано по ролям!** " + strings.Join(mentions, " ")
		}

		b.respond(s, i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseUpdateMessage,
			Data: &discordgo.InteractionResponseData{
				Content:    content,
				Embeds:     []*discordgo.MessageEmbed{buildLFGEmbed(*party)},
				Components: buildLFGComponents(*party),
			},
		})

	case strings.HasPrefix(customID, lfgLeavePrefix):
		partyID := parseID(strings.TrimPrefix(customID, lfgLeavePrefix))
		party, removed, err := b.services.Activity.LeaveLFG(partyID, userID)
		if err != nil {
			b.respondMessage(s, i.Interaction, "ℹ️ Пати уже закрыто.", true)
			return
		}
		if !removed {
			b.respondMessage(s, i.Interaction, "ℹ️ Вас нет в этом пати.", true)
			return
		}
		if party.Closed {
			b.respond(s, i.Interaction, &discordgo.InteractionResponse{
				Type: discordgo.InteractionResponseUpdateMessage,
				Data: &discordgo.InteractionResponseData{
					Content:    fmt.Sprintf("🔒 **Пати #%d закрыто (все участники вышли).**", partyID),
					Embeds:     []*discordgo.MessageEmbed{},
					Components: []discordgo.MessageComponent{},
				},
			})
			return
		}
		b.respond(s, i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseUpdateMessage,
			Data: &discordgo.InteractionResponseData{
				Content:    "",
				Embeds:     []*discordgo.MessageEmbed{buildLFGEmbed(*party)},
				Components: buildLFGComponents(*party),
			},
		})

	case strings.HasPrefix(customID, lfgClosePrefix):
		partyID := parseID(strings.TrimPrefix(customID, lfgClosePrefix))
		closed, err := b.services.Activity.CloseLFG(partyID, userID, b.canRefereeMatches(member))
		if err != nil {
			if errors.Is(err, application.ErrLFGNotLeader) {
				b.respondMessage(s, i.Interaction, "⛔ Закрыть пати может только создатель или судья.", true)
				return
			}
			b.respondMessage(s, i.Interaction, "ℹ️ Пати уже закрыто.", true)
			return
		}
		if closed.VoiceID != "" {
			chID := closed.VoiceID
			b.goBackground("cleanup-lfg-voice", interactionTimeout, func(context.Context) {
				if _, err := s.ChannelDelete(chID); err != nil {
					b.logger.Warn("lfg: failed to delete party voice %s: %v", chID, err)
				}
			})
		}
		b.respond(s, i.Interaction, &discordgo.InteractionResponse{
			Type: discordgo.InteractionResponseUpdateMessage,
			Data: &discordgo.InteractionResponseData{
				Content:    fmt.Sprintf("🔒 **Пати #%d закрыто.**", partyID),
				Embeds:     []*discordgo.MessageEmbed{},
				Components: []discordgo.MessageComponent{},
			},
		})
	}
}

func (b *Bot) provisionPartyVoice(s *discordgo.Session, guildID string, partyID, limit int, memberIDs []string) string {
	if s == nil || guildID == "" {
		return ""
	}
	parentID := b.resolveVoiceCategoryID(s)
	botUserID := ""
	if s.State != nil && s.State.User != nil {
		botUserID = s.State.User.ID
	}
	overwrites := buildTeamVoiceOverwrites(guildID, botUserID, b.refereeRoleID, memberIDs)
	ch, err := s.GuildChannelCreateComplex(guildID, discordgo.GuildChannelCreateData{
		Name:                 fmt.Sprintf("🎮 Пати #%d", partyID),
		Type:                 discordgo.ChannelTypeGuildVoice,
		UserLimit:            limit,
		ParentID:             parentID,
		PermissionOverwrites: overwrites,
	})
	if err != nil {
		b.logger.Warn("lfg: failed to create voice for party #%d: %v", partyID, err)
		return ""
	}
	for _, uid := range memberIDs {
		if s.State != nil {
			if vs, err := s.State.VoiceState(guildID, uid); err != nil || vs == nil || vs.ChannelID == "" {
				continue
			}
		}
		cid := ch.ID
		_ = s.GuildMemberMove(guildID, uid, &cid)
	}
	return ch.ID
}

func buildLFGEmbed(p application.LFGParty) *discordgo.MessageEmbed {
	formatName := "Фулл 5 (строго по 1 на роль)"
	if p.TargetSize == 3 {
		formatName = "Трио (3 разные роли)"
	}

	var sb strings.Builder
	rankText := p.RankReq
	if rankText == "" {
		rankText = "Любой ранг"
	}
	sb.WriteString(fmt.Sprintf("🏅 **Ранг:** %s · 👥 **Состав:** `%d/%d` · 📋 %s\n",
		rankText, len(p.Members), p.TargetSize, formatName))
	if p.Note != "" {
		sb.WriteString(fmt.Sprintf("💬 **Комментарий:** %s\n", p.Note))
	}
	if p.VoiceID != "" {
		sb.WriteString(fmt.Sprintf("🔊 **Войс пати:** <#%s>\n", p.VoiceID))
	}
	sb.WriteString("\n**Слоты по ролям:**\n")

	for _, r := range domain.AllMixRoles() {
		if m, ok := p.Members[r]; ok {
			sb.WriteString(fmt.Sprintf("%s — <@%s> ✅\n", r.Display(), m.DiscordID))
		} else if !p.IsFull() {
			sb.WriteString(fmt.Sprintf("%s — *⬜ Свободно*\n", r.Display()))
		}
	}

	col := colorBlue
	title := fmt.Sprintf("🔎 Поиск пати #%d (%d/%d)", p.ID, len(p.Members), p.TargetSize)
	if p.IsFull() {
		col = colorGreen
		title = fmt.Sprintf("🔥 Пати #%d собрано! (%d/%d)", p.ID, len(p.Members), p.TargetSize)
	}

	return &discordgo.MessageEmbed{
		Title:       title,
		Description: sb.String(),
		Color:       col,
		Footer:      &discordgo.MessageEmbedFooter{Text: "Выберите свободную роль ниже · 1 игрок = 1 линия (без дублей ролей)"},
	}
}

func buildLFGComponents(p application.LFGParty) []discordgo.MessageComponent {
	roleButtons := make([]discordgo.MessageComponent, 0, 5)
	for _, r := range domain.AllMixRoles() {
		_, taken := p.Members[r]
		disabled := taken || p.IsFull()
		style := discordgo.PrimaryButton
		if taken {
			style = discordgo.SecondaryButton
		}
		roleButtons = append(roleButtons, discordgo.Button{
			Label:    r.Label(),
			Style:    style,
			CustomID: fmt.Sprintf("%s%d_%s", lfgRoleBtnPrefix, p.ID, r),
			Emoji:    &discordgo.ComponentEmoji{Name: r.Emoji()},
			Disabled: disabled,
		})
	}

	return []discordgo.MessageComponent{
		discordgo.ActionsRow{Components: roleButtons},
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: "Выйти", Style: discordgo.SecondaryButton, CustomID: fmt.Sprintf("%s%d", lfgLeavePrefix, p.ID), Emoji: &discordgo.ComponentEmoji{Name: "🚪"}},
			discordgo.Button{Label: "Закрыть пати", Style: discordgo.DangerButton, CustomID: fmt.Sprintf("%s%d", lfgClosePrefix, p.ID), Emoji: &discordgo.ComponentEmoji{Name: "❌"}},
		}},
	}
}

func parseLFGRoleCustomID(customID string) (int, domain.MixRole, bool) {
	rest, ok := strings.CutPrefix(customID, lfgRoleBtnPrefix)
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
