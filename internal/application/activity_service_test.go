package application

import (
	"context"
	"errors"
	"testing"

	"blackwatch/internal/domain"
	"blackwatch/internal/models"
)

func TestLFGStrictRoleBalance(t *testing.T) {
	svc := NewActivityService(nil, nil, nil, nil)

	party, err := svc.CreateLFG("g1", "c1", "u1", "Leader", 5, domain.RoleJungle, "Мифик", "вечерний пуш")
	if err != nil {
		t.Fatalf("CreateLFG failed: %v", err)
	}
	if len(party.Members) != 1 || party.Members[domain.RoleJungle].DiscordID != "u1" {
		t.Fatalf("unexpected initial members: %+v", party.Members)
	}

	// Duplicate lane must be rejected.
	if _, _, err := svc.JoinLFG(party.ID, "u2", "Player2", domain.RoleJungle); !errors.Is(err, ErrLFGRoleTaken) {
		t.Fatalf("expected ErrLFGRoleTaken for duplicate lane, got %v", err)
	}

	// Fill remaining 4 distinct lanes.
	for idx, tc := range []struct {
		uid  string
		role domain.MixRole
	}{
		{"u2", domain.RoleGold},
		{"u3", domain.RoleMid},
		{"u4", domain.RoleEXP},
		{"u5", domain.RoleRoam},
	} {
		updated, filled, err := svc.JoinLFG(party.ID, tc.uid, tc.uid, tc.role)
		if err != nil {
			t.Fatalf("JoinLFG %s (%s) failed: %v", tc.uid, tc.role, err)
		}
		wantFilled := idx == 3
		if filled != wantFilled {
			t.Fatalf("step %d: filled=%v, want %v", idx, filled, wantFilled)
		}
		if len(updated.Members) != idx+2 {
			t.Fatalf("step %d: members=%d, want %d", idx, len(updated.Members), idx+2)
		}
	}

	// Switching role inside a 3-stack works cleanly without duplicating the player.
	trio, err := svc.CreateLFG("g1", "c1", "u1", "Leader", 3, domain.RoleJungle, "", "")
	if err != nil {
		t.Fatalf("CreateLFG trio failed: %v", err)
	}
	switched, _, err := svc.JoinLFG(trio.ID, "u1", "Leader", domain.RoleMid)
	if err != nil {
		t.Fatalf("role switch failed: %v", err)
	}
	if len(switched.Members) != 1 {
		t.Fatalf("expected 1 member after role switch, got %d", len(switched.Members))
	}
	if _, ok := switched.Members[domain.RoleMid]; !ok {
		t.Fatalf("expected leader on Mid after switch, got %+v", switched.Members)
	}
}

func TestDuelLifecycle(t *testing.T) {
	svc := NewActivityService(nil, nil, nil, nil)
	ctx := context.Background()

	if _, err := svc.ChallengeDuel(ctx, "g1", "c1", "u1", "A", "u1", "A", "Chou", 0); !errors.Is(err, ErrDuelSelf) {
		t.Fatalf("expected ErrDuelSelf, got %v", err)
	}

	duel, err := svc.ChallengeDuel(ctx, "g1", "c1", "u1", "A", "u2", "B", "Chou", 0)
	if err != nil {
		t.Fatalf("ChallengeDuel failed: %v", err)
	}
	if _, err := svc.AcceptDuel(ctx, duel.ID, "u1"); !errors.Is(err, ErrDuelNotParticipant) {
		t.Fatalf("challenger should not accept own duel, got %v", err)
	}
	acc, err := svc.AcceptDuel(ctx, duel.ID, "u2")
	if err != nil || acc.Status != DuelAccepted {
		t.Fatalf("AcceptDuel failed: %+v, %v", acc, err)
	}
	res, err := svc.ResolveDuel(ctx, duel.ID, "u2")
	if err != nil || res.Status != DuelCompleted || res.WinnerID != "u2" {
		t.Fatalf("ResolveDuel failed: %+v, %v", res, err)
	}
}

func TestWeightedRaffleSelection(t *testing.T) {
	if _, err := pickWeightedRaffleWinner(nil); !errors.Is(err, ErrNoRaffleTickets) {
		t.Fatalf("expected ErrNoRaffleTickets, got %v", err)
	}

	entries := []models.RaffleEntry{
		{PlayerID: 1, DiscordID: "u1", Name: "Heavy", Tickets: 9},
		{PlayerID: 2, DiscordID: "u2", Name: "Light", Tickets: 1},
	}
	res, err := pickWeightedRaffleWinner(entries)
	if err != nil {
		t.Fatalf("pickWeightedRaffleWinner failed: %v", err)
	}
	if res.TotalTickets != 10 || res.Participants != 2 {
		t.Fatalf("unexpected totals: %+v", res)
	}
	if res.Winner.DiscordID != "u1" && res.Winner.DiscordID != "u2" {
		t.Fatalf("unexpected winner: %+v", res.Winner)
	}
}
