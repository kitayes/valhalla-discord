package domain

import "fmt"

// Tier represents the competitive rank tier of a player (classic esports SS -> F ladder).
type Tier string

const (
	TierSS       Tier = "SS"
	TierS        Tier = "S"
	TierA        Tier = "A"
	TierB        Tier = "B"
	TierC        Tier = "C"
	TierD        Tier = "D"
	TierF        Tier = "F"
	TierUnranked Tier = "UNRANKED"
)

var TierRoleNames = map[Tier]string{
	TierSS: "SS",
	TierS:  "S",
	TierA:  "A",
	TierB:  "B",
	TierC:  "C",
	TierD:  "D",
	TierF:  "F",
}

// DetermineTier maps MMR to the SS -> F ladder.
// Boundaries 1800 (S) and 2200 (SS) stay aligned with Elo K-factor thresholds.
func DetermineTier(mmr int) Tier {
	switch {
	case mmr >= 2200:
		return TierSS
	case mmr >= 1800:
		return TierS
	case mmr >= 1500:
		return TierA
	case mmr >= 1250:
		return TierB
	case mmr >= 1000:
		return TierC
	case mmr >= 750:
		return TierD
	default:
		return TierF
	}
}

func FormatTierDisplay(t Tier) string {
	switch t {
	case TierSS:
		return "🏆 SS-Tier"
	case TierS:
		return "🟣 S-Tier"
	case TierA:
		return "🔵 A-Tier"
	case TierB:
		return "🟢 B-Tier"
	case TierC:
		return "⚪ C-Tier"
	case TierD:
		return "🟠 D-Tier"
	case TierF:
		return "🔴 F-Tier"
	default:
		return "▫️ Unranked"
	}
}

func FormatTierShort(t Tier) string {
	switch t {
	case TierSS:
		return "SS"
	case TierS:
		return "S"
	case TierA:
		return "A"
	case TierB:
		return "B"
	case TierC:
		return "C"
	case TierD:
		return "D"
	case TierF:
		return "F"
	default:
		return "Unranked"
	}
}

func FormatTierWithMMR(mmr int) string {
	tier := DetermineTier(mmr)
	return fmt.Sprintf("%s (%d MMR)", FormatTierDisplay(tier), mmr)
}
