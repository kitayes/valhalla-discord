package application

import (
	"context"
	"crypto/rand"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"time"

	"blackwatch/internal/domain"
	"blackwatch/internal/models"
)

const (
	// inactivityTimeout is how long a player may sit idle before being warned.
	inactivityTimeout = 45 * time.Minute
	// inactivityGrace is how much longer they get to react to that warning
	// before being removed from the queue.
	inactivityGrace = 2 * time.Minute
)

type LobbyMatchRepository interface {
	Create(ctx context.Context, req models.CreateLobbyMatchRequest) (int, error)
	GetByID(ctx context.Context, id int) (*models.LobbyMatch, error)
	AtomicSetWinner(ctx context.Context, matchID int, winner string) (bool, error)
	GetActiveByGuild(ctx context.Context, guildID string) (*models.LobbyMatch, error)
	GetPlayerMMRsBatch(ctx context.Context, playerIDs []int) (map[int]int, error)
	UpdatePlayerMMR(ctx context.Context, playerID, newMMR, matchID int) error
	GetMMRHistory(ctx context.Context, playerID, limit int) ([]models.MMRChange, error)
	SaveThreadID(ctx context.Context, matchID int, threadID string) error
	GetByThreadID(ctx context.Context, threadID string) (*models.LobbyMatch, error)
	GetPlayerNamesByMatchID(ctx context.Context, matchID int) ([]string, error)
	OpenBetting(ctx context.Context, matchID int, window time.Duration) error
	CloseBetting(ctx context.Context, matchID int) error
	CloseExpiredBetting(ctx context.Context) (int, error)
	CancelMatch(ctx context.Context, matchID int) ([]int, error)
	SaveMedals(ctx context.Context, matchID int, mvp, svp string) error
}

// QueueBanRepository is the subset of repository needed for queue bans.
type QueueBanRepository interface {
	BanPlayer(ctx context.Context, discordID, reason string, bannedUntil time.Time) error
	IsBanned(ctx context.Context, discordID string) (bool, error)
	GetBanInfo(ctx context.Context, discordID string) (string, time.Time, error)
	PurgeExpired(ctx context.Context) (int, error)
}

// LobbyNotifier is a callback to send a message to a Discord user (for inactivity alerts).
type LobbyNotifier func(userID, message string)

// LobbyPlace is where a player ended up after joining.
type LobbyPlace string

const (
	// PlaceMain means the player is in the active mix pool.
	PlaceMain LobbyPlace = "main"
	// PlaceAlreadyQueued means the player already held a slot and the press was
	// taken as an activity confirmation. TryAddPlayer never returns it — it is
	// what the delivery layer records after handling domain.ErrAlreadyQueued.
	PlaceAlreadyQueued LobbyPlace = "already-queued"
)

// QueueBanError carries the ban details a delivery layer needs to tell the user
// when their block expires. It wraps domain.ErrQueueBanned so callers that only
// care about the category can use errors.Is.
type QueueBanError struct {
	Reason string
	Until  time.Time
}

func (e *QueueBanError) Error() string {
	return fmt.Sprintf("queue ban until %s: %s", e.Until.Format(time.RFC3339), e.Reason)
}

func (e *QueueBanError) Unwrap() error { return domain.ErrQueueBanned }

// LobbyEntry is a read-only snapshot of a player in the mix pool.
type LobbyEntry struct {
	Player       models.Player
	DiscordID    string
	Roles        []domain.MixRole
	JoinedAt     time.Time
	LastActivity time.Time
}

type lobbyEntry struct {
	player       models.Player
	discordID    string // for ban checks, draft picks, and inactivity alerts
	roles        []domain.MixRole
	joinedAt     time.Time
	lastActivity time.Time
	warned       bool // an inactivity warning has already been sent
}

func (e lobbyEntry) snapshot() LobbyEntry {
	roles := make([]domain.MixRole, len(e.roles))
	copy(roles, e.roles)
	return LobbyEntry{
		Player:       e.player,
		DiscordID:    e.discordID,
		Roles:        roles,
		JoinedAt:     e.joinedAt,
		LastActivity: e.lastActivity,
	}
}

// notice is a message queued while the lobby mutex is held; it is delivered
// after the lock is released so a slow Discord call never blocks the queue.
type notice struct {
	discordID string
	message   string
}

// LobbyService manages the unlimited mix pool, role selections, captain drafts,
// inactivity tracking, and queue bans.
type LobbyService struct {
	mu          sync.RWMutex
	mainQueue   []lobbyEntry // unlimited mix pool
	lastRoles   map[int][]domain.MixRole
	drafts      map[int]*draft
	nextDraftID int
	isOpen      bool
	coin        func() int // returns 0 or 1; overridable in tests

	logger       Logger
	matchRepo    LobbyMatchRepository
	queueBanRepo QueueBanRepository
	sheetSyncer  func(mmrUpdates map[int]int)

	// callbackMu guards the hooks below. They are wired after construction —
	// the Telegram bot they call into cannot exist before the services do — and
	// by then the Discord handler goroutines are already reading them.
	callbackMu        sync.RWMutex
	notifier          LobbyNotifier
	matchLiveCallback func(matchID int, capA, capB string, window time.Duration)
}

func cryptoCoin() int {
	n, err := rand.Int(rand.Reader, big.NewInt(2))
	if err != nil {
		return int(time.Now().UnixNano() & 1)
	}
	return int(n.Int64())
}

// NewLobbyService creates a LobbyService.
func NewLobbyService(logger Logger, matchRepo LobbyMatchRepository, queueBanRepo QueueBanRepository) *LobbyService {
	return &LobbyService{
		mainQueue:    make([]lobbyEntry, 0, 20),
		lastRoles:    make(map[int][]domain.MixRole),
		drafts:       make(map[int]*draft),
		coin:         cryptoCoin,
		logger:       logger,
		matchRepo:    matchRepo,
		queueBanRepo: queueBanRepo,
		isOpen:       true,
	}
}

func (l *LobbyService) SetSheetSyncer(syncer func(mmrUpdates map[int]int)) { l.sheetSyncer = syncer }

// SetNotifier installs the sink for inactivity alerts.
func (l *LobbyService) SetNotifier(n LobbyNotifier) {
	l.callbackMu.Lock()
	defer l.callbackMu.Unlock()
	l.notifier = n
}

// SetMatchLiveCallback installs the hook fired when a match goes live.
func (l *LobbyService) SetMatchLiveCallback(fn func(matchID int, capA, capB string, window time.Duration)) {
	l.callbackMu.Lock()
	defer l.callbackMu.Unlock()
	l.matchLiveCallback = fn
}

func (l *LobbyService) NotifyMatchLive(matchID int, capA, capB string, window time.Duration) {
	l.callbackMu.RLock()
	fn := l.matchLiveCallback
	l.callbackMu.RUnlock()
	if fn != nil {
		fn(matchID, capA, capB, window)
	}
}

func (l *LobbyService) IsOpen() bool {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.isOpen
}

func (l *LobbyService) OpenLobby() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.isOpen = true
	l.logger.Info("lobby: opened")
}

func (l *LobbyService) CloseLobby() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.isOpen = false
	l.mainQueue = l.mainQueue[:0]
	l.logger.Info("lobby: closed — all players cleared")
}

// TryAddPlayer adds a player to the unlimited mix pool using their last chosen
// roles (or all 5 roles / Fill if they have not picked roles yet).
func (l *LobbyService) TryAddPlayer(ctx context.Context, player models.Player, discordID string) (LobbyPlace, error) {
	roles := l.GetLastRoles(player.ID)
	if len(roles) == 0 {
		roles = domain.AllMixRoles()
	}
	return l.TryAddPlayerWithRoles(ctx, player, discordID, roles)
}

// TryAddPlayerWithRoles adds a player to the unlimited mix pool with explicit
// lane roles.
//
// It returns PlaceMain, or an error explaining why the join was refused:
// domain.ErrInvalidRoles, domain.ErrQueueBanned (as *QueueBanError),
// domain.ErrLobbyClosed, domain.ErrInActiveDraft, or domain.ErrAlreadyQueued.
func (l *LobbyService) TryAddPlayerWithRoles(ctx context.Context, player models.Player, discordID string, roles []domain.MixRole) (LobbyPlace, error) {
	normRoles := domain.NormalizeMixRoles(roles)
	if len(normRoles) == 0 {
		return "", domain.ErrInvalidRoles
	}

	// Ban lookup hits the database — keep it outside the lobby lock.
	banned, err := l.queueBanRepo.IsBanned(ctx, discordID)
	if err != nil {
		return "", fmt.Errorf("lobby: cannot verify queue ban for %s: %w", discordID, err)
	}
	if banned {
		reason, until, err := l.queueBanRepo.GetBanInfo(ctx, discordID)
		if err != nil {
			return "", fmt.Errorf("lobby: cannot read queue ban for %s: %w", discordID, err)
		}
		return "", &QueueBanError{Reason: reason, Until: until}
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	if !l.isOpen {
		return "", domain.ErrLobbyClosed
	}

	if l.inDraftLocked(player.ID) {
		return "", domain.ErrInActiveDraft
	}

	for _, e := range l.mainQueue {
		if e.player.ID == player.ID {
			return "", domain.ErrAlreadyQueued
		}
	}

	now := time.Now()
	saved := make([]domain.MixRole, len(normRoles))
	copy(saved, normRoles)
	l.lastRoles[player.ID] = saved

	entry := lobbyEntry{
		player:       player,
		discordID:    discordID,
		roles:        normRoles,
		joinedAt:     now,
		lastActivity: now,
	}

	l.mainQueue = append(l.mainQueue, entry)
	l.logger.Info("lobby: player %s (ID: %d) joined mix pool (%d total, roles: %s)",
		player.Name, player.ID, len(l.mainQueue), domain.FormatMixRolesCompact(normRoles))
	return PlaceMain, nil
}

// UpdatePlayerRoles updates the roles of a player already in the pool and
// refreshes their activity timestamp.
func (l *LobbyService) UpdatePlayerRoles(playerID int, roles []domain.MixRole) error {
	normRoles := domain.NormalizeMixRoles(roles)
	if len(normRoles) == 0 {
		return domain.ErrInvalidRoles
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	for i := range l.mainQueue {
		if l.mainQueue[i].player.ID == playerID {
			l.mainQueue[i].roles = normRoles
			l.mainQueue[i].lastActivity = now
			l.mainQueue[i].warned = false
			saved := make([]domain.MixRole, len(normRoles))
			copy(saved, normRoles)
			l.lastRoles[playerID] = saved
			l.logger.Info("lobby: player %s (ID: %d) updated roles to %s",
				l.mainQueue[i].player.Name, playerID, domain.FormatMixRolesCompact(normRoles))
			return nil
		}
	}
	return domain.ErrNotInLobby
}

// GetLastRoles returns the roles the player most recently selected, if any.
func (l *LobbyService) GetLastRoles(playerID int) []domain.MixRole {
	l.mu.RLock()
	defer l.mu.RUnlock()
	roles := l.lastRoles[playerID]
	if len(roles) == 0 {
		return nil
	}
	out := make([]domain.MixRole, len(roles))
	copy(out, roles)
	return out
}

// RemovePlayer removes a player from the mix pool. It reports whether the
// player was actually queued.
func (l *LobbyService) RemovePlayer(playerID int) bool {
	l.mu.Lock()
	notices, removed := l.removePlayerLocked(playerID)
	l.mu.Unlock()

	l.dispatch(notices)
	return removed
}

// dispatch delivers queued notices. Must be called without holding l.mu.
func (l *LobbyService) dispatch(notices []notice) {
	l.callbackMu.RLock()
	notify := l.notifier
	l.callbackMu.RUnlock()
	if notify == nil {
		return
	}
	for _, n := range notices {
		if n.discordID != "" {
			notify(n.discordID, n.message)
		}
	}
}

// ClearAll clears every player from the mix pool.
func (l *LobbyService) ClearAll() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.mainQueue = l.mainQueue[:0]
	l.logger.Info("lobby: all players cleared")
}

// PoolSize returns the number of players currently waiting in the mix pool.
func (l *LobbyService) PoolSize() int {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return len(l.mainQueue)
}

// GetActivePlayers returns all players currently in the mix pool.
func (l *LobbyService) GetActivePlayers() []models.Player {
	l.mu.RLock()
	defer l.mu.RUnlock()
	players := make([]models.Player, 0, len(l.mainQueue))
	for _, e := range l.mainQueue {
		players = append(players, e.player)
	}
	return players
}

// GetPoolEntries returns a snapshot of all queued players with their roles.
func (l *LobbyService) GetPoolEntries() []LobbyEntry {
	l.mu.RLock()
	defer l.mu.RUnlock()
	out := make([]LobbyEntry, 0, len(l.mainQueue))
	for _, e := range l.mainQueue {
		out = append(out, e.snapshot())
	}
	return out
}

// GetPoolByRole returns every queued player who signed up for role.
func (l *LobbyService) GetPoolByRole(role domain.MixRole) []LobbyEntry {
	l.mu.RLock()
	defer l.mu.RUnlock()
	out := make([]LobbyEntry, 0, len(l.mainQueue))
	for _, e := range l.mainQueue {
		if domain.HasMixRole(e.roles, role) {
			out = append(out, e.snapshot())
		}
	}
	return out
}

// RoleCounts returns how many queued players can play each role.
func (l *LobbyService) RoleCounts() map[domain.MixRole]int {
	l.mu.RLock()
	defer l.mu.RUnlock()
	counts := make(map[domain.MixRole]int, 5)
	for _, r := range domain.AllMixRoles() {
		counts[r] = 0
	}
	for _, e := range l.mainQueue {
		for _, r := range e.roles {
			counts[r]++
		}
	}
	return counts
}

// IsPlayerActive checks if a player is currently in the mix pool.
func (l *LobbyService) IsPlayerActive(playerID int) bool {
	l.mu.RLock()
	defer l.mu.RUnlock()
	for _, e := range l.mainQueue {
		if e.player.ID == playerID {
			return true
		}
	}
	return false
}

// UpdateActivity updates the last activity timestamp for a player and clears
// any pending inactivity warning.
func (l *LobbyService) UpdateActivity(playerID int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	for i := range l.mainQueue {
		if l.mainQueue[i].player.ID == playerID {
			l.mainQueue[i].lastActivity = now
			l.mainQueue[i].warned = false
			return
		}
	}
}

// CheckInactivity warns idle players and removes those who ignored the warning.
// It is driven by RunInactivitySweeper.
func (l *LobbyService) CheckInactivity() {
	l.mu.Lock()

	now := time.Now()
	warnAfter := now.Add(-inactivityTimeout)
	kickAfter := now.Add(-(inactivityTimeout + inactivityGrace))

	var notices []notice
	var toRemove []lobbyEntry

	for i := range l.mainQueue {
		e := &l.mainQueue[i]
		switch {
		case e.warned && e.lastActivity.Before(kickAfter):
			toRemove = append(toRemove, *e)
		case !e.warned && e.lastActivity.Before(warnAfter):
			e.warned = true
			notices = append(notices, notice{
				discordID: e.discordID,
				message: fmt.Sprintf(
					"⏰ **%s**, вы всё ещё на миксах? Подтвердите активность в течение %d минут (нажмите кнопку на панели лобби), иначе вы будете удалены из пула.",
					e.player.Name, int(inactivityGrace.Minutes())),
			})
		}
	}

	for _, e := range toRemove {
		l.logger.Info("lobby: kicking inactive player %s (ID: %d)", e.player.Name, e.player.ID)
		notices = append(notices, notice{
			discordID: e.discordID,
			message: fmt.Sprintf("👋 **%s**, вы были удалены из пула миксов за неактивность (%d+ мин).",
				e.player.Name, int(inactivityTimeout.Minutes())),
		})
		l.removePlayerLocked(e.player.ID)
	}

	l.mu.Unlock()

	l.dispatch(notices)
}

// RunInactivitySweeper drives CheckInactivity until ctx is cancelled.
func (l *LobbyService) RunInactivitySweeper(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			l.CheckInactivity()
			if n, err := l.queueBanRepo.PurgeExpired(ctx); err != nil {
				l.logger.Warn("lobby: failed to purge expired queue bans: %v", err)
			} else if n > 0 {
				l.logger.Info("lobby: purged %d expired queue ban(s)", n)
			}
		}
	}
}

// removePlayerLocked removes a player from the pool. Must be called with l.mu held.
func (l *LobbyService) removePlayerLocked(playerID int) ([]notice, bool) {
	for i, e := range l.mainQueue {
		if e.player.ID == playerID {
			l.mainQueue = append(l.mainQueue[:i], l.mainQueue[i+1:]...)
			l.logger.Info("lobby: player %s (ID: %d) left mix pool", e.player.Name, playerID)
			return nil, true
		}
	}
	return nil, false
}

// QueueBan bans a player from the lobby.
func (l *LobbyService) QueueBan(ctx context.Context, discordID, reason string, duration time.Duration) error {
	until := time.Now().Add(duration)
	return l.queueBanRepo.BanPlayer(ctx, discordID, reason, until)
}

// FormatPlayerList formats the unlimited mix pool with role breakdown.
func (l *LobbyService) FormatPlayerList() string {
	l.mu.RLock()
	defer l.mu.RUnlock()

	var sb strings.Builder
	if len(l.mainQueue) == 0 {
		sb.WriteString("Пул пока пуст. Заходите на трибуну и жмите кнопку ниже, чтобы участвовать в миксах!")
		return sb.String()
	}

	counts := make(map[domain.MixRole]int, 5)
	for _, e := range l.mainQueue {
		for _, r := range e.roles {
			counts[r]++
		}
	}

	sb.WriteString(fmt.Sprintf("**Участники в пуле: %d** *(без лимита)*\n", len(l.mainQueue)))
	roleParts := make([]string, 0, 5)
	for _, r := range domain.AllMixRoles() {
		roleParts = append(roleParts, fmt.Sprintf("%s %d", r.Display(), counts[r]))
	}
	sb.WriteString(strings.Join(roleParts, " · "))
	sb.WriteString("\n\n")

	const maxShown = 40
	shown := len(l.mainQueue)
	if shown > maxShown {
		shown = maxShown
	}
	for i := 0; i < shown; i++ {
		e := l.mainQueue[i]
		sb.WriteString(fmt.Sprintf("%d. **%s** — %s\n", i+1, e.player.Name, domain.FormatMixRolesCompact(e.roles)))
	}
	if len(l.mainQueue) > maxShown {
		sb.WriteString(fmt.Sprintf("\n*… и ещё %d игроков в пуле*", len(l.mainQueue)-maxShown))
	}
	return sb.String()
}

// GetStatusDetail returns detailed mix pool status with MMR and roles.
func (l *LobbyService) GetStatusDetail(mmrMap map[int]int) string {
	l.mu.RLock()
	defer l.mu.RUnlock()

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("=== ПУЛ МИКСОВ (%d чел.) ===\n\n", len(l.mainQueue)))

	if len(l.mainQueue) == 0 {
		sb.WriteString("Пусто.\n")
		return sb.String()
	}

	totalMMR := 0
	for _, e := range l.mainQueue {
		mmr := mmrMap[e.player.ID]
		totalMMR += mmr
		sb.WriteString(fmt.Sprintf("• **%s** — %d MMR | %s\n", e.player.Name, mmr, domain.FormatMixRolesCompact(e.roles)))
	}
	avg := totalMMR / len(l.mainQueue)
	sb.WriteString(fmt.Sprintf("\nСредний MMR пула: **%d**\n", avg))
	return sb.String()
}

// =====================================================================
// Match Lifecycle Methods
// =====================================================================

func (l *LobbyService) CreateMatch(ctx context.Context, guildID string, captainAID, captainBID int, teamAIDs, teamBIDs []int) (int, error) {
	req := models.CreateLobbyMatchRequest{GuildID: guildID, CaptainAID: captainAID, CaptainBID: captainBID, TeamAIDs: teamAIDs, TeamBIDs: teamBIDs}
	matchID, err := l.matchRepo.Create(ctx, req)
	if err != nil {
		return 0, fmt.Errorf("lobby: failed to create match: %w", err)
	}
	l.logger.Info("lobby: match #%d created (guild: %s, captains: %d vs %d)", matchID, guildID, captainAID, captainBID)
	return matchID, nil
}

func (l *LobbyService) GetMatch(ctx context.Context, matchID int) (*models.LobbyMatch, error) {
	return l.matchRepo.GetByID(ctx, matchID)
}

func (l *LobbyService) GetMatchByThreadID(ctx context.Context, threadID string) (*models.LobbyMatch, error) {
	return l.matchRepo.GetByThreadID(ctx, threadID)
}

func (l *LobbyService) SaveThreadID(ctx context.Context, matchID int, threadID string) error {
	return l.matchRepo.SaveThreadID(ctx, matchID, threadID)
}

func (l *LobbyService) GetPlayerNamesByMatchID(ctx context.Context, matchID int) ([]string, error) {
	return l.matchRepo.GetPlayerNamesByMatchID(ctx, matchID)
}

func (l *LobbyService) AtomicMatchClosure(ctx context.Context, matchID int, winner string) (bool, error) {
	success, err := l.matchRepo.AtomicSetWinner(ctx, matchID, winner)
	if err != nil {
		return false, err
	}
	if success {
		l.logger.Info("lobby: match #%d closed — winner: %s", matchID, winner)
	}
	return success, nil
}

// GetMMRHistory returns a player's recent rating changes, newest first.
func (l *LobbyService) GetMMRHistory(ctx context.Context, playerID, limit int) ([]models.MMRChange, error) {
	return l.matchRepo.GetMMRHistory(ctx, playerID, limit)
}

func (l *LobbyService) GetPlayerMMRsBatch(ctx context.Context, playerIDs []int) (map[int]int, error) {
	return l.matchRepo.GetPlayerMMRsBatch(ctx, playerIDs)
}

func (l *LobbyService) OpenBetting(ctx context.Context, matchID int, window time.Duration) error {
	return l.matchRepo.OpenBetting(ctx, matchID, window)
}

// CloseExpiredBetting shuts every betting window whose deadline has passed.
func (l *LobbyService) CloseExpiredBetting(ctx context.Context) (int, error) {
	return l.matchRepo.CloseExpiredBetting(ctx)
}

func (l *LobbyService) CloseBetting(ctx context.Context, matchID int) error {
	return l.matchRepo.CloseBetting(ctx, matchID)
}

// CancelMatch cancels an active match and returns the 10 player IDs for re-lobbying.
func (l *LobbyService) CancelMatch(ctx context.Context, matchID int) ([]int, error) {
	return l.matchRepo.CancelMatch(ctx, matchID)
}

// SaveMedals stores the MVP/SVPG names recognised on a match screenshot.
func (l *LobbyService) SaveMedals(ctx context.Context, matchID int, mvp, svp string) error {
	return l.matchRepo.SaveMedals(ctx, matchID, mvp, svp)
}

func (l *LobbyService) SyncMMRToSheet(mmrUpdates map[int]int) {
	if l.sheetSyncer != nil {
		l.sheetSyncer(mmrUpdates)
	}
}
