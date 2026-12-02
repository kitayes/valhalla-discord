package application

import (
	"context"
	"errors"
	"testing"

	"blackwatch/internal/domain"
	"blackwatch/internal/models"
)

func TestSnakeDraft12221BothCoinFlips(t *testing.T) {
	for _, first := range []int{0, 1} {
		t.Run("first="+string(rune('A'+first)), func(t *testing.T) {
			l, _ := newTestLobby()
			l.coin = func() int { return first }
			addPlayers(t, l, 14)

			view, err := l.StartDraft(discordID(1), discordID(2))
			if err != nil {
				t.Fatalf("StartDraft failed: %v", err)
			}
			if view.FirstPicker != first || view.Turn != first {
				t.Fatalf("FirstPicker=%d Turn=%d, want %d", view.FirstPicker, view.Turn, first)
			}
			if view.ConsecutivePicksLeft != 1 {
				t.Fatalf("step 0 ConsecutivePicksLeft=%d, want 1", view.ConsecutivePicksLeft)
			}
			if l.PoolSize() != 12 {
				t.Fatalf("pool after taking 2 captains = %d, want 12", l.PoolSize())
			}

			// Exact 1-2-2-2-1 snake sequence relative to first.
			second := 1 - first
			wantTurns := []int{first, second, second, first, first, second, second, first}
			wantConsec := []int{1, 2, 1, 2, 1, 2, 1, 1}

			for step := 0; step < DraftTotalPicks; step++ {
				if view.Turn != wantTurns[step] {
					t.Fatalf("step %d: turn=%d, want %d", step, view.Turn, wantTurns[step])
				}
				if view.ConsecutivePicksLeft != wantConsec[step] {
					t.Fatalf("step %d: consecutive=%d, want %d", step, view.ConsecutivePicksLeft, wantConsec[step])
				}

				// Wrong captain must be refused.
				wrongCap := view.Sides[1-view.Turn].Captain.DiscordID
				if _, err := l.PickPlayer(view.ID, wrongCap, discordID(3+step), domain.RoleMid, false); !errors.Is(err, domain.ErrNotYourTurn) {
					t.Fatalf("step %d: wrong captain got %v, want ErrNotYourTurn", step, err)
				}

				activeCap := view.Sides[view.Turn].Captain.DiscordID
				view, err = l.PickPlayer(view.ID, activeCap, discordID(3+step), domain.RoleJungle, false)
				if err != nil {
					t.Fatalf("step %d: PickPlayer failed: %v", step, err)
				}
			}

			if !view.Complete {
				t.Fatal("draft should be complete after 8 picks")
			}
			if len(view.TeamPlayerIDs(0)) != 5 || len(view.TeamPlayerIDs(1)) != 5 {
				t.Fatalf("team sizes = %d vs %d, want 5 vs 5", len(view.TeamPlayerIDs(0)), len(view.TeamPlayerIDs(1)))
			}
			// 14 started - 10 drafted = 4 remain in pool for next mix.
			if l.PoolSize() != 4 {
				t.Fatalf("remaining pool = %d, want 4", l.PoolSize())
			}
		})
	}
}

func TestDraftUndoAndCancelPreserveRoles(t *testing.T) {
	l, _ := newTestLobby()
	l.coin = func() int { return 0 }

	roles := []domain.MixRole{domain.RoleGold, domain.RoleMid}
	_, _ = l.TryAddPlayerWithRoles(context.Background(), models.Player{ID: 1, Name: "CapA"}, "d1", []domain.MixRole{domain.RoleJungle})
	_, _ = l.TryAddPlayerWithRoles(context.Background(), models.Player{ID: 2, Name: "CapB"}, "d2", []domain.MixRole{domain.RoleRoam})
	_, _ = l.TryAddPlayerWithRoles(context.Background(), models.Player{ID: 3, Name: "Target"}, "d3", roles)

	view, err := l.StartDraft("d1", "d2")
	if err != nil {
		t.Fatalf("StartDraft failed: %v", err)
	}
	if _, err := l.UndoLastPick(view.ID); !errors.Is(err, domain.ErrNothingToUndo) {
		t.Fatalf("undo at step 0 = %v, want ErrNothingToUndo", err)
	}

	// Player in active draft cannot re-join the pool.
	if _, err := l.TryAddPlayer(context.Background(), models.Player{ID: 1, Name: "CapA"}, "d1"); !errors.Is(err, domain.ErrInActiveDraft) {
		t.Fatalf("active captain rejoin = %v, want ErrInActiveDraft", err)
	}

	view, err = l.PickPlayer(view.ID, "d1", "d3", domain.RoleGold, false)
	if err != nil {
		t.Fatalf("pick failed: %v", err)
	}
	if l.PoolSize() != 0 || view.Step != 1 || view.Turn != 1 {
		t.Fatalf("after pick: pool=%d step=%d turn=%d", l.PoolSize(), view.Step, view.Turn)
	}

	view, err = l.UndoLastPick(view.ID)
	if err != nil {
		t.Fatalf("UndoLastPick failed: %v", err)
	}
	if view.Step != 0 || view.Turn != 0 || l.PoolSize() != 1 {
		t.Fatalf("after undo: pool=%d step=%d turn=%d", l.PoolSize(), view.Step, view.Turn)
	}
	if len(l.GetPoolByRole(domain.RoleGold)) != 1 || len(l.GetPoolByRole(domain.RoleMid)) != 1 {
		t.Fatal("undone player lost their roles on return to pool")
	}

	if _, err := l.CancelDraft(view.ID); err != nil {
		t.Fatalf("CancelDraft failed: %v", err)
	}
	if l.PoolSize() != 3 {
		t.Fatalf("pool after cancel = %d, want 3", l.PoolSize())
	}
}

func TestParallelDraftsCannotDoublePickSamePlayer(t *testing.T) {
	l, _ := newTestLobby()
	l.coin = func() int { return 0 }
	addPlayers(t, l, 22)

	d1, err := l.StartDraft(discordID(1), discordID(2))
	if err != nil {
		t.Fatalf("draft 1 failed: %v", err)
	}
	d2, err := l.StartDraft(discordID(3), discordID(4))
	if err != nil {
		t.Fatalf("draft 2 failed: %v", err)
	}

	if _, err := l.PickPlayer(d1.ID, discordID(1), discordID(5), domain.RoleEXP, false); err != nil {
		t.Fatalf("draft 1 pick failed: %v", err)
	}
	if _, err := l.PickPlayer(d2.ID, discordID(3), discordID(5), domain.RoleEXP, false); !errors.Is(err, domain.ErrNotInLobby) {
		t.Fatalf("draft 2 double-pick got %v, want ErrNotInLobby", err)
	}
}
