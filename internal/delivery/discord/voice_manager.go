package discord

import (
	"fmt"
	"time"

	"github.com/bwmarrin/discordgo"
)

type matchVoicePair struct {
	guildID        string
	teamAChannelID string
	teamBChannelID string
	at             time.Time
}

// isUserOnStage reports whether userID is currently connected to the configured
// mix Stage channel (Трибуна). When MIX_STAGE_CHANNEL_ID is empty, the check is
// disabled and every user passes.
func (b *Bot) isUserOnStage(guildID, userID string) bool {
	if b.cfg == nil || b.cfg.MixStageChannelID == "" {
		return true
	}
	if b.session == nil || b.session.State == nil {
		return false
	}
	vs, err := b.session.State.VoiceState(guildID, userID)
	if err != nil || vs == nil {
		return false
	}
	return vs.ChannelID == b.cfg.MixStageChannelID
}

// stageMemberSet returns the set of Discord user IDs currently connected to the
// configured Stage channel. Empty when Stage is unconfigured or unavailable.
func (b *Bot) stageMemberSet(guildID string) map[string]bool {
	if b.cfg == nil || b.cfg.MixStageChannelID == "" || b.session == nil || b.session.State == nil {
		return nil
	}
	guild, err := b.session.State.Guild(guildID)
	if err != nil || guild == nil {
		return nil
	}
	out := make(map[string]bool, len(guild.VoiceStates))
	for _, vs := range guild.VoiceStates {
		if vs != nil && vs.ChannelID == b.cfg.MixStageChannelID {
			out[vs.UserID] = true
		}
	}
	return out
}

func (b *Bot) autoVoiceEnabled() bool {
	if b.cfg == nil {
		return false
	}
	return b.cfg.MixVoiceCategoryID != "" || b.cfg.MixStageChannelID != ""
}

func (b *Bot) resolveVoiceCategoryID(s *discordgo.Session) string {
	if b.cfg == nil {
		return ""
	}
	if b.cfg.MixVoiceCategoryID != "" {
		return b.cfg.MixVoiceCategoryID
	}
	if b.cfg.MixStageChannelID == "" || s == nil {
		return ""
	}
	if s.State != nil {
		if ch, err := s.State.Channel(b.cfg.MixStageChannelID); err == nil && ch != nil && ch.ParentID != "" {
			return ch.ParentID
		}
	}
	if ch, err := s.Channel(b.cfg.MixStageChannelID); err == nil && ch != nil {
		return ch.ParentID
	}
	return ""
}

// provisionMatchVoices creates two private team voice channels for a drafted
// match, moves any connected players straight into their team channel, and
// stores the channel IDs for cleanup on match closure/cancellation.
//
// All Discord operations are best-effort: missing ManageChannels or MoveMembers
// permissions are logged without aborting the match.
func (b *Bot) provisionMatchVoices(
	s *discordgo.Session,
	guildID string,
	matchID int,
	teamADiscordIDs, teamBDiscordIDs []string,
) (teamAChannelID, teamBChannelID string) {
	if !b.autoVoiceEnabled() || s == nil || guildID == "" {
		return "", ""
	}

	parentID := b.resolveVoiceCategoryID(s)
	botUserID := ""
	if s.State != nil && s.State.User != nil {
		botUserID = s.State.User.ID
	}

	createTeamChannel := func(name string, memberIDs []string) string {
		overwrites := buildTeamVoiceOverwrites(guildID, botUserID, b.refereeRoleID, memberIDs)
		ch, err := s.GuildChannelCreateComplex(guildID, discordgo.GuildChannelCreateData{
			Name:                 name,
			Type:                 discordgo.ChannelTypeGuildVoice,
			UserLimit:            teamSize,
			ParentID:             parentID,
			PermissionOverwrites: overwrites,
		})
		if err != nil {
			b.logger.Warn("voice: failed to create %q for match #%d: %v", name, matchID, err)
			return ""
		}
		return ch.ID
	}

	teamAChannelID = createTeamChannel(fmt.Sprintf("🔵 Team A #%d", matchID), teamADiscordIDs)
	teamBChannelID = createTeamChannel(fmt.Sprintf("🔴 Team B #%d", matchID), teamBDiscordIDs)

	if teamAChannelID == "" && teamBChannelID == "" {
		return "", ""
	}

	b.setMatchVoices(matchID, matchVoicePair{
		guildID:        guildID,
		teamAChannelID: teamAChannelID,
		teamBChannelID: teamBChannelID,
		at:             time.Now(),
	})

	moveConnected := func(channelID string, memberIDs []string) {
		if channelID == "" {
			return
		}
		for _, uid := range memberIDs {
			if uid == "" {
				continue
			}
			// Only move players who are already in a voice/stage channel;
			// Discord rejects GuildMemberMove for disconnected users.
			if s.State != nil {
				if vs, err := s.State.VoiceState(guildID, uid); err != nil || vs == nil || vs.ChannelID == "" {
					continue
				}
			}
			cid := channelID
			if err := s.GuildMemberMove(guildID, uid, &cid); err != nil {
				b.logger.Warn("voice: failed to move user %s to %s: %v", uid, channelID, err)
			}
		}
	}

	moveConnected(teamAChannelID, teamADiscordIDs)
	moveConnected(teamBChannelID, teamBDiscordIDs)

	b.logger.Info("voice: match #%d channels provisioned (Team A: %s, Team B: %s)", matchID, teamAChannelID, teamBChannelID)
	return teamAChannelID, teamBChannelID
}

func buildTeamVoiceOverwrites(guildID, botUserID, refereeRoleID string, memberIDs []string) []*discordgo.PermissionOverwrite {
	overwrites := []*discordgo.PermissionOverwrite{
		{
			ID:   guildID,
			Type: discordgo.PermissionOverwriteTypeRole,
			Deny: discordgo.PermissionVoiceConnect,
		},
	}

	if botUserID != "" {
		overwrites = append(overwrites, &discordgo.PermissionOverwrite{
			ID:    botUserID,
			Type:  discordgo.PermissionOverwriteTypeMember,
			Allow: discordgo.PermissionViewChannel | discordgo.PermissionVoiceConnect | discordgo.PermissionManageChannels | discordgo.PermissionVoiceMoveMembers,
		})
	}

	if refereeRoleID != "" {
		overwrites = append(overwrites, &discordgo.PermissionOverwrite{
			ID:    refereeRoleID,
			Type:  discordgo.PermissionOverwriteTypeRole,
			Allow: discordgo.PermissionViewChannel | discordgo.PermissionVoiceConnect | discordgo.PermissionVoiceSpeak | discordgo.PermissionVoiceMoveMembers,
		})
	}

	seen := make(map[string]bool, len(memberIDs))
	for _, uid := range memberIDs {
		if uid == "" || uid == botUserID || seen[uid] {
			continue
		}
		seen[uid] = true
		overwrites = append(overwrites, &discordgo.PermissionOverwrite{
			ID:    uid,
			Type:  discordgo.PermissionOverwriteTypeMember,
			Allow: discordgo.PermissionViewChannel | discordgo.PermissionVoiceConnect | discordgo.PermissionVoiceSpeak,
		})
	}

	return overwrites
}

// cleanupMatchVoices deletes the temporary Team A / Team B voice channels for a
// finished or cancelled match. When returnToStage is true and MIX_STAGE_CHANNEL_ID
// is configured, any players still inside those voice channels are moved back to
// the Stage first.
func (b *Bot) cleanupMatchVoices(s *discordgo.Session, matchID int, returnToStage bool) {
	pair, ok := b.popMatchVoices(matchID)
	if !ok || s == nil {
		return
	}

	if returnToStage && b.cfg != nil && b.cfg.MixStageChannelID != "" && s.State != nil {
		if guild, err := s.State.Guild(pair.guildID); err == nil && guild != nil {
			stageID := b.cfg.MixStageChannelID
			for _, vs := range guild.VoiceStates {
				if vs == nil {
					continue
				}
				if vs.ChannelID != "" && (vs.ChannelID == pair.teamAChannelID || vs.ChannelID == pair.teamBChannelID) {
					if err := s.GuildMemberMove(pair.guildID, vs.UserID, &stageID); err != nil {
						b.logger.Warn("voice: failed to return user %s to stage %s: %v", vs.UserID, stageID, err)
					}
				}
			}
		}
	}

	for _, chID := range []string{pair.teamAChannelID, pair.teamBChannelID} {
		if chID == "" {
			continue
		}
		if _, err := s.ChannelDelete(chID); err != nil {
			b.logger.Warn("voice: failed to delete channel %s for match #%d: %v", chID, matchID, err)
		}
	}
	b.logger.Info("voice: cleaned up match #%d voice channels", matchID)
}
