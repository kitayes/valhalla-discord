package application

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"time"

	"blackwatch/internal/domain"
	"blackwatch/internal/models"
	"blackwatch/internal/repository"
)

const (
	DuelWinBonusCoins      = 35
	DuelMaxStakeCoins      = 2000
	QuizWinRewardCoins     = 30
	CommendReceiverCoins   = 20
	CommendSenderCoins     = 5
	duelTTL                = 2 * time.Hour
	lfgTTL                 = 2 * time.Hour
)

var (
	ErrDuelNotFound       = errors.New("дуэль не найдена или истекла")
	ErrDuelSelf           = errors.New("нельзя вызвать самого себя на дуэль")
	ErrDuelNotParticipant = errors.New("вы не участвуете в этой дуэли")
	ErrDuelInvalidState   = errors.New("недопустимое действие для текущего статуса дуэли")
	ErrDuelStakeInvalid   = errors.New("ставка должна быть от 0 до 2000 ValCoins")

	ErrLFGNotFound        = errors.New("пати не найдена или закрыта")
	ErrLFGFull            = errors.New("пати уже полностью собрана")
	ErrLFGRoleTaken       = errors.New("эта роль уже занята в пати")
	ErrLFGNotLeader       = errors.New("только создатель пати может распустить её")
	ErrLFGInvalidSize     = errors.New("формат пати может быть 3 (трио) или 5 (фулл-стак)")
	ErrLFGInvalidRole     = errors.New("выберите корректную роль MLBB")

	ErrAlreadyCommended   = errors.New("вы уже похвалили тиммейта в этом матче")
	ErrSelfCommend        = errors.New("нельзя похвалить самого себя")
	ErrNoRaffleTickets    = errors.New("ни у кого нет билетов розыгрыша")
)

type DuelStatus string

const (
	DuelPending   DuelStatus = "PENDING"
	DuelAccepted  DuelStatus = "ACCEPTED"
	DuelCompleted DuelStatus = "COMPLETED"
	DuelDeclined  DuelStatus = "DECLINED"
)

// DuelChallenge tracks an active 1v1 challenge between two Discord users.
type DuelChallenge struct {
	ID             int
	GuildID        string
	ChannelID      string
	ChallengerID   string
	ChallengerName string
	OpponentID     string
	OpponentName   string
	Hero           string // optional mirror hero (empty = free pick)
	Stake          int
	Status         DuelStatus
	WinnerID       string
	CreatedAt      time.Time
}

// LFGMember represents one player occupying a unique MLBB lane inside an LFG party.
type LFGMember struct {
	DiscordID string
	Name      string
	Role      domain.MixRole
}

// LFGParty tracks a role-balanced 3-stack or 5-stack party finder card.
// At most one player may hold each MLBB lane (strict role balance).
type LFGParty struct {
	ID         int
	GuildID    string
	ChannelID  string
	LeaderID   string
	LeaderName string
	TargetSize int // 3 or 5
	RankReq    string
	Note       string
	VoiceID    string
	Members    map[domain.MixRole]LFGMember // strict 1-per-lane map
	Closed     bool
	CreatedAt  time.Time
}

// Clone returns a shallow-safe copy for rendering outside the lock.
func (p *LFGParty) Clone() LFGParty {
	cp := *p
	cp.Members = make(map[domain.MixRole]LFGMember, len(p.Members))
	for r, m := range p.Members {
		cp.Members[r] = m
	}
	return cp
}

// IsFull reports whether the party has reached its target player count.
func (p *LFGParty) IsFull() bool {
	return len(p.Members) >= p.TargetSize
}

// MemberDiscordIDs returns all Discord IDs currently holding a role in the party.
func (p *LFGParty) MemberDiscordIDs() []string {
	out := make([]string, 0, len(p.Members))
	for _, r := range domain.AllMixRoles() {
		if m, ok := p.Members[r]; ok && m.DiscordID != "" {
			out = append(out, m.DiscordID)
		}
	}
	return out
}

// RaffleDrawResult describes the winner selected in a weighted diamond raffle.
type RaffleDrawResult struct {
	Winner       models.RaffleEntry
	TotalTickets int
	Participants int
}

// ActivityService coordinates 1v1 duels, strict role-balanced LFG parties,
// hero visual quiz rewards, post-match teammate commends, and weighted diamond
// raffles, settling all currency movements via the unified ValCoins EconomyService.
type ActivityService struct {
	repo     repository.Activity
	economy  *EconomyService
	matchSvc MatchService
	logger   Logger

	mu          sync.Mutex
	nextDuelID  int
	duels       map[int]*DuelChallenge
	nextLFGID   int
	lfgParties  map[int]*LFGParty
}

func NewActivityService(
	repo repository.Activity,
	economy *EconomyService,
	matchSvc MatchService,
	logger Logger,
) *ActivityService {
	seed := int(time.Now().Unix()%100000) * 10
	return &ActivityService{
		repo:       repo,
		economy:    economy,
		matchSvc:   matchSvc,
		logger:     logger,
		nextDuelID: seed + 1,
		duels:      make(map[int]*DuelChallenge),
		nextLFGID:  seed + 1,
		lfgParties: make(map[int]*LFGParty),
	}
}

func (s *ActivityService) GetProfile(ctx context.Context, discordID string) (*models.ActivityProfile, error) {
	if s.repo == nil {
		return &models.ActivityProfile{DiscordID: discordID}, nil
	}
	return s.repo.GetProfile(ctx, discordID)
}

// =====================================================================
// 1v1 Duels
// =====================================================================

func (s *ActivityService) ChallengeDuel(
	ctx context.Context,
	guildID, channelID string,
	challengerID, challengerName string,
	opponentID, opponentName string,
	hero string,
	stake int,
) (*DuelChallenge, error) {
	if challengerID == opponentID {
		return nil, ErrDuelSelf
	}
	if stake < 0 || stake > DuelMaxStakeCoins {
		return nil, ErrDuelStakeInvalid
	}

	if stake > 0 {
		if err := s.requireBalance(ctx, challengerID, stake); err != nil {
			return nil, fmt.Errorf("у вас недостаточно %s для ставки %d: %w", domain.CurrencyName, stake, err)
		}
		if err := s.requireBalance(ctx, opponentID, stake); err != nil {
			return nil, fmt.Errorf("у соперника недостаточно %s (или не привязан `/bind`) для ставки %d: %w", domain.CurrencyName, stake, err)
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.purgeExpiredDuelsLocked()

	s.nextDuelID++
	d := &DuelChallenge{
		ID:             s.nextDuelID,
		GuildID:        guildID,
		ChannelID:      channelID,
		ChallengerID:   challengerID,
		ChallengerName: challengerName,
		OpponentID:     opponentID,
		OpponentName:   opponentName,
		Hero:           strings.TrimSpace(hero),
		Stake:          stake,
		Status:         DuelPending,
		CreatedAt:      time.Now(),
	}
	s.duels[d.ID] = d
	cp := *d
	return &cp, nil
}

func (s *ActivityService) AcceptDuel(ctx context.Context, duelID int, actorID string) (*DuelChallenge, error) {
	s.mu.Lock()
	d, ok := s.duels[duelID]
	if !ok {
		s.mu.Unlock()
		return nil, ErrDuelNotFound
	}
	if d.Status != DuelPending {
		s.mu.Unlock()
		return nil, ErrDuelInvalidState
	}
	if actorID != d.OpponentID {
		s.mu.Unlock()
		return nil, ErrDuelNotParticipant
	}
	stake := d.Stake
	challengerID := d.ChallengerID
	opponentID := d.OpponentID
	s.mu.Unlock()

	if stake > 0 {
		if err := s.requireBalance(ctx, challengerID, stake); err != nil {
			return nil, fmt.Errorf("у инициатора недостаточно %s: %w", domain.CurrencyName, err)
		}
		if err := s.requireBalance(ctx, opponentID, stake); err != nil {
			return nil, fmt.Errorf("у вас недостаточно %s: %w", domain.CurrencyName, err)
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok = s.duels[duelID]
	if !ok || d.Status != DuelPending {
		return nil, ErrDuelInvalidState
	}
	d.Status = DuelAccepted
	cp := *d
	return &cp, nil
}

func (s *ActivityService) DeclineDuel(duelID int, actorID string) (*DuelChallenge, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.duels[duelID]
	if !ok {
		return nil, ErrDuelNotFound
	}
	if d.Status != DuelPending {
		return nil, ErrDuelInvalidState
	}
	if actorID != d.OpponentID && actorID != d.ChallengerID {
		return nil, ErrDuelNotParticipant
	}
	d.Status = DuelDeclined
	cp := *d
	return &cp, nil
}

// ResolveDuel settles an accepted duel, transfers any ValCoins stake from loser
// to winner, awards the winner bonus ValCoins, and persists the W/L record.
func (s *ActivityService) ResolveDuel(ctx context.Context, duelID int, winnerID string) (*DuelChallenge, error) {
	s.mu.Lock()
	d, ok := s.duels[duelID]
	if !ok {
		s.mu.Unlock()
		return nil, ErrDuelNotFound
	}
	if d.Status != DuelAccepted {
		s.mu.Unlock()
		return nil, ErrDuelInvalidState
	}
	if winnerID != d.ChallengerID && winnerID != d.OpponentID {
		s.mu.Unlock()
		return nil, ErrDuelNotParticipant
	}
	loserID := d.ChallengerID
	if winnerID == d.ChallengerID {
		loserID = d.OpponentID
	}
	stake := d.Stake
	d.Status = DuelCompleted
	d.WinnerID = winnerID
	cp := *d
	s.mu.Unlock()

	if s.repo != nil {
		if err := s.repo.RecordDuelResult(ctx, winnerID, loserID); err != nil && s.logger != nil {
			s.logger.Warn("activity: failed to record duel #%d result: %v", duelID, err)
		}
	}

	if s.economy != nil && s.matchSvc != nil {
		winPID, _, winErr := s.matchSvc.GetPlayerByDiscordID(ctx, winnerID)
		losePID, _, loseErr := s.matchSvc.GetPlayerByDiscordID(ctx, loserID)
		if stake > 0 && winErr == nil && loseErr == nil {
			if _, err := s.economy.TransferDuelStake(ctx, losePID, winPID, stake); err != nil && s.logger != nil {
				s.logger.Warn("activity: failed to transfer duel #%d stake (%d): %v", duelID, stake, err)
			}
		}
		if winErr == nil {
			ref := fmt.Sprintf("duel:%d", duelID)
			_, _, _, _ = s.economy.GrantActivityCoins(ctx, winPID, DuelWinBonusCoins, domain.LedgerReasonDuelWin, ref, fmt.Sprintf("Победа в дуэли 1v1 #%d", duelID))
		}
	}

	return &cp, nil
}

func (s *ActivityService) GetDuel(duelID int) (*DuelChallenge, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.duels[duelID]
	if !ok {
		return nil, false
	}
	cp := *d
	return &cp, true
}

func (s *ActivityService) purgeExpiredDuelsLocked() {
	cutoff := time.Now().Add(-duelTTL)
	for id, d := range s.duels {
		if d.CreatedAt.Before(cutoff) {
			delete(s.duels, id)
		}
	}
}

func (s *ActivityService) requireBalance(ctx context.Context, discordID string, needed int) error {
	if s.economy == nil || s.matchSvc == nil {
		return nil
	}
	pid, _, err := s.matchSvc.GetPlayerByDiscordID(ctx, discordID)
	if err != nil {
		return domain.ErrPlayerNotFound
	}
	econ, err := s.economy.GetPlayerEconomy(ctx, pid)
	if err != nil {
		return err
	}
	if econ.Points < needed {
		return domain.ErrInsufficientPoints
	}
	return nil
}

// =====================================================================
// Role-Balanced LFG Party Finder (strict 1 player per MLBB lane)
// =====================================================================

func (s *ActivityService) CreateLFG(
	guildID, channelID, leaderID, leaderName string,
	targetSize int,
	leaderRole domain.MixRole,
	rankReq, note string,
) (*LFGParty, error) {
	if targetSize != 3 && targetSize != 5 {
		return nil, ErrLFGInvalidSize
	}
	parsedRole, ok := domain.ParseMixRole(string(leaderRole))
	if !ok {
		return nil, ErrLFGInvalidRole
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.purgeExpiredLFGLocked()

	s.nextLFGID++
	p := &LFGParty{
		ID:         s.nextLFGID,
		GuildID:    guildID,
		ChannelID:  channelID,
		LeaderID:   leaderID,
		LeaderName: leaderName,
		TargetSize: targetSize,
		RankReq:    strings.TrimSpace(rankReq),
		Note:       strings.TrimSpace(note),
		Members: map[domain.MixRole]LFGMember{
			parsedRole: {
				DiscordID: leaderID,
				Name:      leaderName,
				Role:      parsedRole,
			},
		},
		CreatedAt: time.Now(),
	}
	s.lfgParties[p.ID] = p
	cp := p.Clone()
	return &cp, nil
}

// JoinLFG assigns the user to the requested MLBB lane. If the user is already
// in the party on another lane, their role switches cleanly without duplicating
// the player. Returns (partySnapshot, justFilled, err).
func (s *ActivityService) JoinLFG(partyID int, userID, userName string, role domain.MixRole) (*LFGParty, bool, error) {
	parsedRole, ok := domain.ParseMixRole(string(role))
	if !ok {
		return nil, false, ErrLFGInvalidRole
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	p, exists := s.lfgParties[partyID]
	if !exists || p.Closed {
		return nil, false, ErrLFGNotFound
	}

	if holder, taken := p.Members[parsedRole]; taken {
		if holder.DiscordID == userID {
			cp := p.Clone()
			return &cp, false, nil
		}
		return nil, false, ErrLFGRoleTaken
	}

	// Check if already in party on another role (role switch).
	var existingRole domain.MixRole
	for r, m := range p.Members {
		if m.DiscordID == userID {
			existingRole = r
			break
		}
	}

	wasFull := p.IsFull()
	if existingRole == "" && wasFull {
		return nil, false, ErrLFGFull
	}

	if existingRole != "" {
		delete(p.Members, existingRole)
	}
	p.Members[parsedRole] = LFGMember{
		DiscordID: userID,
		Name:      userName,
		Role:      parsedRole,
	}

	justFilled := !wasFull && p.IsFull()
	cp := p.Clone()
	return &cp, justFilled, nil
}

func (s *ActivityService) LeaveLFG(partyID int, userID string) (*LFGParty, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	p, exists := s.lfgParties[partyID]
	if !exists || p.Closed {
		return nil, false, ErrLFGNotFound
	}

	for r, m := range p.Members {
		if m.DiscordID == userID {
			delete(p.Members, r)
			if len(p.Members) == 0 {
				p.Closed = true
			}
			cp := p.Clone()
			return &cp, true, nil
		}
	}
	cp := p.Clone()
	return &cp, false, nil
}

func (s *ActivityService) CloseLFG(partyID int, actorID string, isAdmin bool) (*LFGParty, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	p, exists := s.lfgParties[partyID]
	if !exists || p.Closed {
		return nil, ErrLFGNotFound
	}
	if !isAdmin && p.LeaderID != actorID {
		return nil, ErrLFGNotLeader
	}
	p.Closed = true
	cp := p.Clone()
	return &cp, nil
}

func (s *ActivityService) SetLFGVoiceChannel(partyID int, voiceID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.lfgParties[partyID]; ok {
		p.VoiceID = voiceID
	}
}

func (s *ActivityService) purgeExpiredLFGLocked() {
	cutoff := time.Now().Add(-lfgTTL)
	for id, p := range s.lfgParties {
		if p.CreatedAt.Before(cutoff) {
			delete(s.lfgParties, id)
		}
	}
}

// =====================================================================
// Hero Visual Quiz + Post-Match Commends + Weighted Diamond Raffle
// =====================================================================

// RecordQuizWin records a quiz win and credits ValCoins if the user has a bound profile.
func (s *ActivityService) RecordQuizWin(ctx context.Context, discordID string, roundID int) (totalWins int, credited bool, newBalance int, err error) {
	if s.repo != nil {
		totalWins, err = s.repo.RecordQuizWin(ctx, discordID)
		if err != nil {
			return 0, false, 0, err
		}
	} else {
		totalWins = 1
	}

	if s.economy != nil && s.matchSvc != nil {
		if pid, _, pErr := s.matchSvc.GetPlayerByDiscordID(ctx, discordID); pErr == nil {
			ref := fmt.Sprintf("quiz:%d", roundID)
			_, bal, applied, gErr := s.economy.GrantActivityCoins(ctx, pid, QuizWinRewardCoins, domain.LedgerReasonQuizWin, ref, "Победа в викторине «Угадай героя»")
			if gErr == nil && applied {
				credited = true
				newBalance = bal
			}
		}
	}
	return totalWins, credited, newBalance, nil
}

// GiveCommend records a teammate commend for a match and awards ValCoins to both players.
func (s *ActivityService) GiveCommend(ctx context.Context, matchID int, fromDiscordID, toDiscordID string) error {
	if fromDiscordID == toDiscordID {
		return ErrSelfCommend
	}
	if s.repo != nil {
		inserted, err := s.repo.GiveCommend(ctx, matchID, fromDiscordID, toDiscordID)
		if err != nil {
			return err
		}
		if !inserted {
			return ErrAlreadyCommended
		}
	}

	if s.economy != nil && s.matchSvc != nil {
		if toPID, _, err := s.matchSvc.GetPlayerByDiscordID(ctx, toDiscordID); err == nil {
			ref := fmt.Sprintf("commend:recv:%d:%s", matchID, fromDiscordID)
			_, _, _, _ = s.economy.GrantActivityCoins(ctx, toPID, CommendReceiverCoins, domain.LedgerReasonCommend, ref, fmt.Sprintf("Респект от тиммейта в матче #%d", matchID))
		}
		if fromPID, _, err := s.matchSvc.GetPlayerByDiscordID(ctx, fromDiscordID); err == nil {
			ref := fmt.Sprintf("commend:give:%d", matchID)
			_, _, _, _ = s.economy.GrantActivityCoins(ctx, fromPID, CommendSenderCoins, domain.LedgerReasonCommend, ref, fmt.Sprintf("За похвалу тиммейта в матче #%d", matchID))
		}
	}
	return nil
}

// DrawRaffleWinner picks a random winner weighted by raffle_tickets using crypto/rand,
// and optionally resets all tickets after the draw.
func (s *ActivityService) DrawRaffleWinner(ctx context.Context, resetAfter bool) (*RaffleDrawResult, error) {
	if s.repo == nil {
		return nil, ErrNoRaffleTickets
	}
	entries, err := s.repo.ListRaffleEntries(ctx)
	if err != nil {
		return nil, err
	}
	res, err := pickWeightedRaffleWinner(entries)
	if err != nil {
		return nil, err
	}
	if resetAfter {
		if _, rErr := s.repo.ResetRaffleTickets(ctx); rErr != nil && s.logger != nil {
			s.logger.Warn("activity: failed to reset raffle tickets: %v", rErr)
		}
	}
	return res, nil
}

func pickWeightedRaffleWinner(entries []models.RaffleEntry) (*RaffleDrawResult, error) {
	total := 0
	valid := make([]models.RaffleEntry, 0, len(entries))
	for _, e := range entries {
		if e.Tickets > 0 {
			total += e.Tickets
			valid = append(valid, e)
		}
	}
	if total <= 0 {
		return nil, ErrNoRaffleTickets
	}

	n, err := rand.Int(rand.Reader, big.NewInt(int64(total)))
	if err != nil {
		return nil, fmt.Errorf("activity: crypto/rand raffle draw failed: %w", err)
	}
	roll := int(n.Int64())
	acc := 0
	for _, e := range valid {
		acc += e.Tickets
		if roll < acc {
			return &RaffleDrawResult{
				Winner:       e,
				TotalTickets: total,
				Participants: len(valid),
			}, nil
		}
	}
	return &RaffleDrawResult{
		Winner:       valid[len(valid)-1],
		TotalTickets: total,
		Participants: len(valid),
	}, nil
}
