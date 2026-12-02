package domain

import (
	"strings"
	"testing"
)

func TestDetermineTier(t *testing.T) {
	tests := []struct {
		mmr  int
		want Tier
	}{
		{mmr: 0, want: TierF},
		{mmr: 749, want: TierF},
		{mmr: 750, want: TierD},
		{mmr: 999, want: TierD},
		{mmr: 1000, want: TierC},
		{mmr: 1249, want: TierC},
		{mmr: 1250, want: TierB},
		{mmr: 1499, want: TierB},
		{mmr: 1500, want: TierA},
		{mmr: 1799, want: TierA},
		{mmr: 1800, want: TierS},
		{mmr: 2199, want: TierS},
		{mmr: 2200, want: TierSS},
		{mmr: 9999, want: TierSS},
	}
	for _, tt := range tests {
		if got := DetermineTier(tt.mmr); got != tt.want {
			t.Errorf("DetermineTier(%d) = %q, want %q", tt.mmr, got, tt.want)
		}
	}
}

func TestDetermineTierBoundariesMatchKFactor(t *testing.T) {
	// The tier ladder and the Elo K-factor ladder share their 1800/2200 cuts.
	// If one moves without the other, ranks and rating volatility drift apart.
	if DetermineTier(1800) != TierS || selectKFactor(1800) != KFactorBase {
		t.Error("1800 boundary diverged between tiers and K-factor")
	}
	if DetermineTier(2200) != TierSS || selectKFactor(2200) != KFactorLow {
		t.Error("2200 boundary diverged between tiers and K-factor")
	}
}

func TestFormatTierDisplayCoversEveryTier(t *testing.T) {
	for _, tier := range []Tier{TierSS, TierS, TierA, TierB, TierC, TierD, TierF, TierUnranked} {
		got := FormatTierDisplay(tier)
		if got == "" {
			t.Errorf("FormatTierDisplay(%q) returned empty string", tier)
		}
		if tier != TierUnranked && !strings.Contains(got, string(tier)) {
			t.Errorf("FormatTierDisplay(%q) = %q, expected it to name the tier", tier, got)
		}
		if short := FormatTierShort(tier); short == "" {
			t.Errorf("FormatTierShort(%q) returned empty string", tier)
		}
	}
}

func TestFormatTierWithMMR(t *testing.T) {
	got := FormatTierWithMMR(2500)
	if !strings.Contains(got, "SS") || !strings.Contains(got, "2500") {
		t.Errorf("FormatTierWithMMR(2500) = %q, want tier name and MMR", got)
	}
}
