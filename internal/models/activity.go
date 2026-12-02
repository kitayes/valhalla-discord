package models

import "time"

// ActivityProfile stores a user's community activity statistics (1v1 duels,
// hero visual quiz wins, and post-match teammate commends).
// Currency (ValCoins) and raffle tickets live in players + currency_ledger.
type ActivityProfile struct {
	DiscordID        string    `json:"discord_id"`
	DuelWins         int       `json:"duel_wins"`
	DuelLosses       int       `json:"duel_losses"`
	QuizWins         int       `json:"quiz_wins"`
	CommendsReceived int       `json:"commends_received"`
	CommendsGiven    int       `json:"commends_given"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// RaffleEntry represents one ticket holder in the diamond raffle pool.
type RaffleEntry struct {
	PlayerID  int    `json:"player_id"`
	DiscordID string `json:"discord_id"`
	Name      string `json:"name"`
	Tickets   int    `json:"tickets"`
}
