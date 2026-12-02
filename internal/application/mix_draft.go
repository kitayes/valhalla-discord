package application

import (
	"time"

	"blackwatch/internal/domain"
	"blackwatch/internal/models"
)

const (
	// DraftPicksPerTeam is how many players each captain picks; with the captain
	// that makes a 5-player side.
	DraftPicksPerTeam = 4
	// DraftTotalPicks is the total number of captain picks in a 5v5 draft.
	DraftTotalPicks = DraftPicksPerTeam * 2
)

// snakeOrder defines the 1-2-2-2-1 snake draft offsets relative to firstPicker.
// Total: 4 picks for firstPicker (steps 0, 3, 4, 7) and 4 for the other captain
// (steps 1, 2, 5, 6).
var snakeOrder = [DraftTotalPicks]int{0, 1, 1, 0, 0, 1, 1, 0}

type draftPick struct {
	side       int
	entry      lobbyEntry
	pickedRole domain.MixRole
}

// draft is one 5v5 game being drafted by two captains out of the unlimited mix
// pool. It shares LobbyService.mu with mainQueue so picking removes a player
// from the pool and assigns them to a team atomically across concurrent drafts.
type draft struct {
	id          int
	captains    [2]lobbyEntry
	teams       [2][]draftPick
	history     []draftPick
	firstPicker int // 0 or 1 from coin flip
	step        int // 0..DraftTotalPicks
}

// DraftPlayer is a captain or drafted player snapshot for rendering and match creation.
type DraftPlayer struct {
	Player     models.Player
	DiscordID  string
	Roles      []domain.MixRole
	PickedRole domain.MixRole // optional role tab the captain picked them under
}

// DraftSide is one team in a draft.
type DraftSide struct {
	Captain DraftPlayer
	Picks   []DraftPlayer
}

// DraftView is an immutable snapshot of a draft for Discord rendering and match creation.
type DraftView struct {
	ID                   int
	Sides                [2]DraftSide
	FirstPicker          int  // 0 or 1 — who won the coin flip
	Turn                 int  // 0 or 1 — who picks next (meaningful when !Complete)
	Step                 int  // number of picks completed so far (0..8)
	TotalPicks           int  // always 8
	ConsecutivePicksLeft int  // 1 or 2 — how many picks in a row the active captain has now
	Complete             bool
}

// TeamPlayerIDs returns the 5 player IDs for side (captain first, then picks).
func (v DraftView) TeamPlayerIDs(side int) []int {
	out := make([]int, 0, 1+len(v.Sides[side].Picks))
	out = append(out, v.Sides[side].Captain.Player.ID)
	for _, p := range v.Sides[side].Picks {
		out = append(out, p.Player.ID)
	}
	return out
}

// TeamDiscordIDs returns the 5 Discord IDs for side (captain first, then picks).
func (v DraftView) TeamDiscordIDs(side int) []string {
	out := make([]string, 0, 1+len(v.Sides[side].Picks))
	out = append(out, v.Sides[side].Captain.DiscordID)
	for _, p := range v.Sides[side].Picks {
		out = append(out, p.DiscordID)
	}
	return out
}

// TeamNames returns the 5 player nicknames for side (captain first, then picks).
func (v DraftView) TeamNames(side int) []string {
	out := make([]string, 0, 1+len(v.Sides[side].Picks))
	out = append(out, v.Sides[side].Captain.Player.Name)
	for _, p := range v.Sides[side].Picks {
		out = append(out, p.Player.Name)
	}
	return out
}

func (d *draft) complete() bool {
	return d.step >= DraftTotalPicks
}

func (d *draft) currentTurn() int {
	if d.complete() {
		return d.firstPicker
	}
	return (d.firstPicker + snakeOrder[d.step]) % 2
}

func (d *draft) consecutivePicksLeft() int {
	if d.complete() {
		return 0
	}
	turn := d.currentTurn()
	count := 0
	for s := d.step; s < DraftTotalPicks; s++ {
		if (d.firstPicker+snakeOrder[s])%2 != turn {
			break
		}
		count++
	}
	return count
}

func (d *draft) view() DraftView {
	v := DraftView{
		ID:                   d.id,
		FirstPicker:          d.firstPicker,
		Turn:                 d.currentTurn(),
		Step:                 d.step,
		TotalPicks:           DraftTotalPicks,
		ConsecutivePicksLeft: d.consecutivePicksLeft(),
		Complete:             d.complete(),
	}
	for side := range d.captains {
		capRoles := make([]domain.MixRole, len(d.captains[side].roles))
		copy(capRoles, d.captains[side].roles)
		v.Sides[side].Captain = DraftPlayer{
			Player:    d.captains[side].player,
			DiscordID: d.captains[side].discordID,
			Roles:     capRoles,
		}
		picks := make([]DraftPlayer, len(d.teams[side]))
		for i, pk := range d.teams[side] {
			r := make([]domain.MixRole, len(pk.entry.roles))
			copy(r, pk.entry.roles)
			picks[i] = DraftPlayer{
				Player:     pk.entry.player,
				DiscordID:  pk.entry.discordID,
				Roles:      r,
				PickedRole: pk.pickedRole,
			}
		}
		v.Sides[side].Picks = picks
	}
	return v
}

func (d *draft) has(playerID int) bool {
	for side := range d.captains {
		if d.captains[side].player.ID == playerID {
			return true
		}
		for _, pk := range d.teams[side] {
			if pk.entry.player.ID == playerID {
				return true
			}
		}
	}
	return false
}

// StartDraft opens a 1-2-2-2-1 snake draft with two captains identified by
// Discord ID. Both must be in the mix pool; they are atomically removed from
// the pool and a random coin flip picks who drafts first.
func (l *LobbyService) StartDraft(captainA, captainB string) (DraftView, error) {
	if captainA == "" || captainB == "" {
		return DraftView{}, domain.ErrNotInLobby
	}
	if captainA == captainB {
		return DraftView{}, domain.ErrSameCaptain
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	if !l.inPoolLocked(captainA) || !l.inPoolLocked(captainB) {
		return DraftView{}, domain.ErrNotInLobby
	}

	a, _ := l.takeFromPoolLocked(captainA)
	b, _ := l.takeFromPoolLocked(captainB)

	l.nextDraftID++
	first := l.coin() & 1
	d := &draft{
		id:          l.nextDraftID,
		captains:    [2]lobbyEntry{a, b},
		firstPicker: first,
	}
	l.drafts[d.id] = d
	v := d.view()
	l.logger.Info("lobby: draft #%d started (%s vs %s, first pick: %s)",
		v.ID, v.Sides[0].Captain.Player.Name, v.Sides[1].Captain.Player.Name,
		v.Sides[first].Captain.Player.Name)
	return v, nil
}

// GetDraft returns a snapshot of an open draft.
func (l *LobbyService) GetDraft(draftID int) (DraftView, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()

	d, ok := l.drafts[draftID]
	if !ok {
		return DraftView{}, domain.ErrDraftNotFound
	}
	return d.view(), nil
}

// PickPlayer moves targetDiscordID from the mix pool onto the current-turn
// captain's team and advances the 1-2-2-2-1 snake order. When refereeOverride is
// true, a referee may make the pick on behalf of the active captain.
func (l *LobbyService) PickPlayer(draftID int, pickerDiscordID, targetDiscordID string, pickedRole domain.MixRole, refereeOverride bool) (DraftView, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	d, ok := l.drafts[draftID]
	if !ok {
		return DraftView{}, domain.ErrDraftNotFound
	}
	if d.complete() {
		return DraftView{}, domain.ErrDraftComplete
	}

	turn := d.currentTurn()
	if !refereeOverride {
		if pickerDiscordID != d.captains[0].discordID && pickerDiscordID != d.captains[1].discordID {
			return DraftView{}, domain.ErrNotCaptain
		}
		if pickerDiscordID != d.captains[turn].discordID {
			return DraftView{}, domain.ErrNotYourTurn
		}
	}

	entry, ok := l.takeFromPoolLocked(targetDiscordID)
	if !ok {
		return DraftView{}, domain.ErrNotInLobby
	}

	pk := draftPick{side: turn, entry: entry, pickedRole: pickedRole}
	d.teams[turn] = append(d.teams[turn], pk)
	d.history = append(d.history, pk)
	d.step++

	l.logger.Info("lobby: draft #%d pick %d/%d — %s drafted %s (%s)",
		draftID, d.step, DraftTotalPicks,
		d.captains[turn].player.Name, entry.player.Name, pickedRole.Label())
	return d.view(), nil
}

// UndoLastPick rolls back the most recent pick and returns that player to the
// mix pool (preserving their roles). Only valid while the draft is still open.
func (l *LobbyService) UndoLastPick(draftID int) (DraftView, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	d, ok := l.drafts[draftID]
	if !ok {
		return DraftView{}, domain.ErrDraftNotFound
	}
	if d.complete() {
		return DraftView{}, domain.ErrDraftComplete
	}
	if len(d.history) == 0 {
		return DraftView{}, domain.ErrNothingToUndo
	}

	last := d.history[len(d.history)-1]
	d.history = d.history[:len(d.history)-1]
	team := d.teams[last.side]
	d.teams[last.side] = team[:len(team)-1]
	d.step--

	if l.isOpen {
		l.requeueLocked(last.entry, time.Now())
	}
	l.logger.Info("lobby: draft #%d undid pick %s", draftID, last.entry.player.Name)
	return d.view(), nil
}

// FinishDraft closes a completed draft once its match has been created. Its
// players stay out of the pool because they are now in a match.
func (l *LobbyService) FinishDraft(draftID int) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.drafts[draftID]; !ok {
		return domain.ErrDraftNotFound
	}
	delete(l.drafts, draftID)
	return nil
}

// CancelDraft cancels an unfinished draft and returns its captains and picks to
// the mix pool (unless the lobby is closed).
func (l *LobbyService) CancelDraft(draftID int) (DraftView, error) {
	return l.closeDraft(draftID, false)
}

// AbortDraft closes a draft even if complete (used if DB match creation fails
// after the 8th pick) and returns all 10 players back to the pool.
func (l *LobbyService) AbortDraft(draftID int) (DraftView, error) {
	return l.closeDraft(draftID, true)
}

func (l *LobbyService) closeDraft(draftID int, allowComplete bool) (DraftView, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	d, ok := l.drafts[draftID]
	if !ok {
		return DraftView{}, domain.ErrDraftNotFound
	}
	if d.complete() && !allowComplete {
		return DraftView{}, domain.ErrDraftComplete
	}
	delete(l.drafts, draftID)

	if l.isOpen {
		now := time.Now()
		for side := range d.captains {
			l.requeueLocked(d.captains[side], now)
			for _, pk := range d.teams[side] {
				l.requeueLocked(pk.entry, now)
			}
		}
	}
	l.logger.Info("lobby: draft #%d cancelled", draftID)
	return d.view(), nil
}

func (l *LobbyService) inPoolLocked(discordID string) bool {
	for _, e := range l.mainQueue {
		if e.discordID == discordID {
			return true
		}
	}
	return false
}

func (l *LobbyService) takeFromPoolLocked(discordID string) (lobbyEntry, bool) {
	for i, e := range l.mainQueue {
		if e.discordID == discordID {
			l.mainQueue = append(l.mainQueue[:i], l.mainQueue[i+1:]...)
			return e, true
		}
	}
	return lobbyEntry{}, false
}

func (l *LobbyService) requeueLocked(e lobbyEntry, now time.Time) {
	for _, existing := range l.mainQueue {
		if existing.player.ID == e.player.ID {
			return
		}
	}
	e.lastActivity = now
	e.warned = false
	l.mainQueue = append(l.mainQueue, e)
}

func (l *LobbyService) inDraftLocked(playerID int) bool {
	for _, d := range l.drafts {
		if d.has(playerID) {
			return true
		}
	}
	return false
}
