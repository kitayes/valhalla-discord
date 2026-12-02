package discord

import (
	"testing"

	"blackwatch/internal/application"
	"blackwatch/internal/domain"
	"blackwatch/pkg/config"

	"github.com/bwmarrin/discordgo"
)

func TestDraftCommandIsRegistered(t *testing.T) {
	byName := commandsByName(t, initBot(t))
	cmd, ok := byName["draft"]
	if !ok {
		t.Fatal("/draft command is not registered")
	}
	if len(cmd.Options) != 2 {
		t.Fatalf("/draft has %d options, want 2 (captain_a, captain_b)", len(cmd.Options))
	}
	for _, opt := range cmd.Options {
		if opt.Type != discordgo.ApplicationCommandOptionUser || !opt.Required {
			t.Errorf("/draft option %q has type=%v required=%v, want required User", opt.Name, opt.Type, opt.Required)
		}
	}
}

func TestDraftCustomIDParsers(t *testing.T) {
	id, role, ok := parseDraftRoleCustomID("draft_role_7_jungle")
	if !ok || id != 7 || role != domain.RoleJungle {
		t.Fatalf("parseDraftRoleCustomID = (%d, %q, %v)", id, role, ok)
	}
	id, role, ok = parseDraftPickCustomID("draft_pick_12_roam")
	if !ok || id != 12 || role != domain.RoleRoam {
		t.Fatalf("parseDraftPickCustomID = (%d, %q, %v)", id, role, ok)
	}
	id, role, page, ok := parseDraftPageCustomID("draft_page_3_mid_2")
	if !ok || id != 3 || role != domain.RoleMid || page != 2 {
		t.Fatalf("parseDraftPageCustomID = (%d, %q, %d, %v)", id, role, page, ok)
	}

	if _, _, ok := parseDraftRoleCustomID("draft_role_bad_mid"); ok {
		t.Error("expected malformed draft role custom ID to be rejected")
	}
	if _, _, _, ok := parseDraftPageCustomID("draft_page_3_mid_-1"); ok {
		t.Error("expected negative page to be rejected")
	}
}

func TestBuildDraftBoardComponentsDisablesEmptyRoles(t *testing.T) {
	view := application.DraftView{ID: 5, Step: 0}
	counts := map[domain.MixRole]int{
		domain.RoleJungle: 3,
		domain.RoleGold:   0,
		domain.RoleMid:    2,
		domain.RoleEXP:    1,
		domain.RoleRoam:   0,
	}
	rows := buildDraftBoardComponents(view, counts)
	if len(rows) != 2 {
		t.Fatalf("expected 2 component rows, got %d", len(rows))
	}
	roleRow := rows[0].(discordgo.ActionsRow)
	if len(roleRow.Components) != 5 {
		t.Fatalf("expected 5 role buttons, got %d", len(roleRow.Components))
	}
	goldBtn := roleRow.Components[1].(discordgo.Button)
	if !goldBtn.Disabled {
		t.Error("Gold button with 0 players must be disabled")
	}
	jglBtn := roleRow.Components[0].(discordgo.Button)
	if jglBtn.Disabled {
		t.Error("Jungle button with 3 players must be enabled")
	}
	ctrlRow := rows[1].(discordgo.ActionsRow)
	undoBtn := ctrlRow.Components[0].(discordgo.Button)
	if !undoBtn.Disabled {
		t.Error("Undo button at step 0 must be disabled")
	}
}

func TestIsUserOnStage(t *testing.T) {
	// Unconfigured Stage channel disables the check.
	b := NewBot(&config.Config{DiscordToken: "test", GuildID: "g1"}, nil, testLogger{})
	if !b.isUserOnStage("g1", "u1") {
		t.Error("expected isUserOnStage=true when MIX_STAGE_CHANNEL_ID is empty")
	}

	// Configured Stage channel checks session state voice states.
	b = NewBot(&config.Config{DiscordToken: "test", GuildID: "g1", MixStageChannelID: "stage-1"}, nil, testLogger{})
	if err := b.Init(); err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	defer b.Stop()

	_ = b.session.State.GuildAdd(&discordgo.Guild{
		ID: "g1",
		VoiceStates: []*discordgo.VoiceState{
			{GuildID: "g1", UserID: "u-on-stage", ChannelID: "stage-1"},
			{GuildID: "g1", UserID: "u-other-vc", ChannelID: "vc-99"},
		},
	})

	if !b.isUserOnStage("g1", "u-on-stage") {
		t.Error("user connected to stage-1 should pass Stage check")
	}
	if b.isUserOnStage("g1", "u-other-vc") {
		t.Error("user in a different voice channel must fail Stage check")
	}
	if b.isUserOnStage("g1", "u-offline") {
		t.Error("disconnected user must fail Stage check")
	}
}

func TestBuildTeamVoiceOverwrites(t *testing.T) {
	overwrites := buildTeamVoiceOverwrites("g1", "bot-1", "ref-role", []string{"u1", "u2", "u1"})
	// @everyone + bot + referee role + 2 unique members = 5
	if len(overwrites) != 5 {
		t.Fatalf("got %d overwrites, want 5", len(overwrites))
	}
	if overwrites[0].ID != "g1" || overwrites[0].Deny&discordgo.PermissionVoiceConnect == 0 {
		t.Errorf("first overwrite should deny @everyone voice connect: %+v", overwrites[0])
	}
}
