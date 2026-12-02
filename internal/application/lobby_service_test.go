package application

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"blackwatch/internal/domain"
	"blackwatch/internal/models"
)

// nopLogger satisfies Logger without producing output during tests.
type nopLogger struct{}

func (nopLogger) Info(string, ...interface{})  {}
func (nopLogger) Error(string, ...interface{}) {}
func (nopLogger) Debug(string, ...interface{}) {}
func (nopLogger) Warn(string, ...interface{})  {}

// recorder captures notifications sent to players.
type recorder struct {
	mu       sync.Mutex
	messages map[string][]string
}

func newRecorder() *recorder {
	return &recorder{messages: make(map[string][]string)}
}

func (r *recorder) notify(userID, message string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.messages[userID] = append(r.messages[userID], message)
}

func (r *recorder) count(userID string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.messages[userID])
}

func newTestLobby() (*LobbyService, *recorder) {
	l, rec, _ := newTestLobbyWithBanRepo(&banRepoStub{})
	return l, rec
}

func newTestLobbyWithBanRepo(repo *banRepoStub) (*LobbyService, *recorder, *banRepoStub) {
	l := NewLobbyService(nopLogger{}, nil, repo)
	rec := newRecorder()
	l.SetNotifier(rec.notify)
	return l, rec, repo
}

func addPlayers(t *testing.T, l *LobbyService, n int) {
	t.Helper()
	for i := 1; i <= n; i++ {
		place, err := l.TryAddPlayer(context.Background(), models.Player{ID: i, Name: name(i)}, discordID(i))
		if err != nil {
			t.Fatalf("player %d rejected: %v", i, err)
		}
		if place != PlaceMain {
			t.Fatalf("player %d got place %q, want %q", i, place, PlaceMain)
		}
	}
}

func name(id int) string      { return fmt.Sprintf("player-%02d", id) }
func discordID(id int) string { return fmt.Sprintf("discord-%02d", id) }

func backdate(l *LobbyService, playerID int, d time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range l.mainQueue {
		if l.mainQueue[i].player.ID == playerID {
			l.mainQueue[i].lastActivity = time.Now().Add(-d)
			return
		}
	}
}

func TestPoolIsUnlimitedBeyondTenPlayers(t *testing.T) {
	l, _ := newTestLobby()
	addPlayers(t, l, 28)

	if got := len(l.GetActivePlayers()); got != 28 {
		t.Fatalf("pool holds %d players, want 28 (no 10-player cap)", got)
	}
	if !l.IsPlayerActive(28) {
		t.Error("28th player must be active in the unlimited pool")
	}
}

func TestPoolRoleSelectionUpdateAndFiltering(t *testing.T) {
	l, _ := newTestLobby()

	if _, err := l.TryAddPlayerWithRoles(context.Background(), models.Player{ID: 1, Name: "Jgl"}, "d1", nil); !errors.Is(err, domain.ErrInvalidRoles) {
		t.Fatalf("empty roles returned %v, want ErrInvalidRoles", err)
	}

	if _, err := l.TryAddPlayerWithRoles(context.Background(), models.Player{ID: 1, Name: "Jgl"}, "d1", []domain.MixRole{domain.RoleJungle, domain.RoleEXP}); err != nil {
		t.Fatalf("join failed: %v", err)
	}
	if _, err := l.TryAddPlayerWithRoles(context.Background(), models.Player{ID: 2, Name: "Fill"}, "d2", domain.AllMixRoles()); err != nil {
		t.Fatalf("join failed: %v", err)
	}

	counts := l.RoleCounts()
	if counts[domain.RoleJungle] != 2 || counts[domain.RoleEXP] != 2 || counts[domain.RoleMid] != 1 {
		t.Fatalf("unexpected role counts: %+v", counts)
	}
	if got := len(l.GetPoolByRole(domain.RoleMid)); got != 1 {
		t.Fatalf("GetPoolByRole(mid) = %d, want 1", got)
	}

	if err := l.UpdatePlayerRoles(1, []domain.MixRole{domain.RoleRoam}); err != nil {
		t.Fatalf("UpdatePlayerRoles failed: %v", err)
	}
	counts = l.RoleCounts()
	if counts[domain.RoleJungle] != 1 || counts[domain.RoleRoam] != 2 {
		t.Fatalf("role counts after update = %+v", counts)
	}

	// Re-joining with TryAddPlayer after leaving restores the player's last roles.
	l.RemovePlayer(1)
	if _, err := l.TryAddPlayer(context.Background(), models.Player{ID: 1, Name: "Jgl"}, "d1"); err != nil {
		t.Fatalf("rejoin failed: %v", err)
	}
	entries := l.GetPoolByRole(domain.RoleRoam)
	if len(entries) != 2 {
		t.Fatalf("expected player 1 to restore Roam role on rejoin, got %d roamers", len(entries))
	}
}

func TestTryAddPlayerRejectsDuplicates(t *testing.T) {
	l, _ := newTestLobby()
	addPlayers(t, l, 3)

	place, err := l.TryAddPlayer(context.Background(), models.Player{ID: 2, Name: name(2)}, discordID(2))
	if !errors.Is(err, domain.ErrAlreadyQueued) {
		t.Errorf("duplicate join returned (%q, %v), want ErrAlreadyQueued", place, err)
	}
	if got := len(l.GetActivePlayers()); got != 3 {
		t.Errorf("queue grew to %d on duplicate join", got)
	}
}

func TestTryAddPlayerRejectedWhenLobbyClosed(t *testing.T) {
	l, _ := newTestLobby()
	l.CloseLobby()

	place, err := l.TryAddPlayer(context.Background(), models.Player{ID: 1, Name: "a"}, "discord-a")
	if place != "" {
		t.Errorf("closed lobby accepted a player into %q", place)
	}
	if !errors.Is(err, domain.ErrLobbyClosed) {
		t.Errorf("closed lobby returned %v, want ErrLobbyClosed", err)
	}
}

func TestCheckInactivityWarnsOnceThenKicks(t *testing.T) {
	l, rec := newTestLobby()
	addPlayers(t, l, 2)

	backdate(l, 1, inactivityTimeout+time.Second)
	l.CheckInactivity()

	if rec.count(discordID(1)) != 1 {
		t.Fatalf("expected exactly one warning, got %d", rec.count(discordID(1)))
	}
	if !l.IsPlayerActive(1) {
		t.Fatal("player kicked before the grace period elapsed")
	}

	l.CheckInactivity()
	if rec.count(discordID(1)) != 1 {
		t.Errorf("warning repeated: %d notifications", rec.count(discordID(1)))
	}
	if !l.IsPlayerActive(1) {
		t.Fatal("player kicked while still inside the grace period")
	}

	backdate(l, 1, inactivityTimeout+inactivityGrace+time.Second)
	l.CheckInactivity()

	if l.IsPlayerActive(1) {
		t.Error("inactive player was never kicked")
	}
	if rec.count(discordID(1)) != 2 {
		t.Errorf("expected a warning and a kick notice, got %d", rec.count(discordID(1)))
	}
	if !l.IsPlayerActive(2) {
		t.Error("active player was removed alongside the idle one")
	}
}

func TestUpdateActivityCancelsPendingWarning(t *testing.T) {
	l, rec := newTestLobby()
	addPlayers(t, l, 1)

	backdate(l, 1, inactivityTimeout+time.Second)
	l.CheckInactivity()
	if rec.count(discordID(1)) != 1 {
		t.Fatalf("expected a warning, got %d", rec.count(discordID(1)))
	}

	l.UpdateActivity(1)
	l.CheckInactivity()

	if !l.IsPlayerActive(1) {
		t.Error("player was kicked despite confirming activity")
	}
	if rec.count(discordID(1)) != 1 {
		t.Errorf("no further notices expected, got %d", rec.count(discordID(1)))
	}
}

func TestConcurrentQueueAccessIsRaceFree(t *testing.T) {
	l, _ := newTestLobby()

	var wg sync.WaitGroup
	for i := 1; i <= 40; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			_, _ = l.TryAddPlayerWithRoles(context.Background(), models.Player{ID: id, Name: "p"}, fmt.Sprintf("d-%d", id), []domain.MixRole{domain.RoleMid})
			_ = l.UpdatePlayerRoles(id, []domain.MixRole{domain.RoleJungle, domain.RoleRoam})
			l.UpdateActivity(id)
			l.GetActivePlayers()
			l.GetPoolEntries()
			l.RoleCounts()
			l.FormatPlayerList()
			l.IsPlayerActive(id)
			l.RemovePlayer(id)
		}(i)
	}
	wg.Wait()

	if got := len(l.GetActivePlayers()); got != 0 {
		t.Errorf("queue should be empty after every player left, got %d", got)
	}
}
