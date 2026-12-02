package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"blackwatch/internal/models"
)

// ActivityPostgres persists 1v1 duel records, hero quiz wins, teammate commends,
// and reads/resets diamond raffle tickets stored on players.
type ActivityPostgres struct {
	db *sql.DB
}

func NewActivityPostgres(db *sql.DB) *ActivityPostgres {
	return &ActivityPostgres{db: db}
}

func (r *ActivityPostgres) GetProfile(ctx context.Context, discordID string) (*models.ActivityProfile, error) {
	p := &models.ActivityProfile{DiscordID: discordID}
	err := r.db.QueryRowContext(ctx, `
		SELECT duel_wins, duel_losses, quiz_wins, commends_received, commends_given, updated_at
		FROM player_activity_stats
		WHERE discord_id = $1
	`, discordID).Scan(
		&p.DuelWins, &p.DuelLosses, &p.QuizWins,
		&p.CommendsReceived, &p.CommendsGiven, &p.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return p, nil
	}
	if err != nil {
		return nil, fmt.Errorf("activity: get profile: %w", err)
	}
	return p, nil
}

func (r *ActivityPostgres) RecordDuelResult(ctx context.Context, winnerDiscordID, loserDiscordID string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // best-effort cleanup

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO player_activity_stats (discord_id, duel_wins, updated_at)
		VALUES ($1, 1, NOW())
		ON CONFLICT (discord_id) DO UPDATE
		SET duel_wins = player_activity_stats.duel_wins + 1,
		    updated_at = NOW()
	`, winnerDiscordID); err != nil {
		return fmt.Errorf("activity: record duel win: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO player_activity_stats (discord_id, duel_losses, updated_at)
		VALUES ($1, 1, NOW())
		ON CONFLICT (discord_id) DO UPDATE
		SET duel_losses = player_activity_stats.duel_losses + 1,
		    updated_at = NOW()
	`, loserDiscordID); err != nil {
		return fmt.Errorf("activity: record duel loss: %w", err)
	}

	return tx.Commit()
}

func (r *ActivityPostgres) RecordQuizWin(ctx context.Context, discordID string) (int, error) {
	var wins int
	err := r.db.QueryRowContext(ctx, `
		INSERT INTO player_activity_stats (discord_id, quiz_wins, updated_at)
		VALUES ($1, 1, NOW())
		ON CONFLICT (discord_id) DO UPDATE
		SET quiz_wins = player_activity_stats.quiz_wins + 1,
		    updated_at = NOW()
		RETURNING quiz_wins
	`, discordID).Scan(&wins)
	if err != nil {
		return 0, fmt.Errorf("activity: record quiz win: %w", err)
	}
	return wins, nil
}

// GiveCommend records a post-match teammate commend. Returns false if the sender
// already commended someone in this match.
func (r *ActivityPostgres) GiveCommend(ctx context.Context, matchID int, fromDiscordID, toDiscordID string) (bool, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback() //nolint:errcheck // best-effort cleanup

	res, err := tx.ExecContext(ctx, `
		INSERT INTO activity_commends (match_id, from_discord_id, to_discord_id)
		VALUES ($1, $2, $3)
		ON CONFLICT (match_id, from_discord_id) DO NOTHING
	`, matchID, fromDiscordID, toDiscordID)
	if err != nil {
		return false, fmt.Errorf("activity: insert commend: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return false, nil
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO player_activity_stats (discord_id, commends_given, updated_at)
		VALUES ($1, 1, NOW())
		ON CONFLICT (discord_id) DO UPDATE
		SET commends_given = player_activity_stats.commends_given + 1,
		    updated_at = NOW()
	`, fromDiscordID); err != nil {
		return false, err
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO player_activity_stats (discord_id, commends_received, updated_at)
		VALUES ($1, 1, NOW())
		ON CONFLICT (discord_id) DO UPDATE
		SET commends_received = player_activity_stats.commends_received + 1,
		    updated_at = NOW()
	`, toDiscordID); err != nil {
		return false, err
	}

	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func (r *ActivityPostgres) ListRaffleEntries(ctx context.Context) ([]models.RaffleEntry, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, COALESCE(discord_id, ''), name, raffle_tickets
		FROM players
		WHERE raffle_tickets > 0 AND is_deleted = FALSE
		ORDER BY raffle_tickets DESC, id ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("activity: list raffle entries: %w", err)
	}
	defer rows.Close() //nolint:errcheck // best-effort cleanup

	var out []models.RaffleEntry
	for rows.Next() {
		var e models.RaffleEntry
		if err := rows.Scan(&e.PlayerID, &e.DiscordID, &e.Name, &e.Tickets); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (r *ActivityPostgres) ResetRaffleTickets(ctx context.Context) (int, error) {
	res, err := r.db.ExecContext(ctx, `UPDATE players SET raffle_tickets = 0 WHERE raffle_tickets > 0`)
	if err != nil {
		return 0, fmt.Errorf("activity: reset raffle tickets: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}
