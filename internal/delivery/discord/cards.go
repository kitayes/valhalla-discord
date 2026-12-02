package discord

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"strings"
	"sync"
	"unicode/utf8"

	"blackwatch/internal/domain"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

// ProfileHeroSlot is one hero rendered with a circular portrait on the profile card.
type ProfileHeroSlot struct {
	Name     string // canonical MLBB hero name (matched against assets/heroes)
	Subtitle string // e.g. "78% WR · 9 игр" or "МЕЙН"
}

// ProfileCardData carries all fields rendered onto the esports PNG profile card.
type ProfileCardData struct {
	PlayerName    string
	PlayerID      int
	MMR           int
	Tier          domain.Tier
	Matches       int
	Wins          int
	Losses        int
	Kills         int
	Deaths        int
	Assists       int
	MVP           int
	SVP           int
	CurrentStreak int
	BestWinStreak int
	RecentForm    []bool // chronological, oldest -> newest
	MMRPoints     []int  // chronological MMR history points
	BestDuo       string // e.g. "PlayerA (78%, 7W-2L)"
	Nemesis       string // e.g. "PlayerB (17%, 1W-5L)"
	CustomTagline string // optional tagline bought in /shop
	HeroSlots     []ProfileHeroSlot
	Badges        []string // short plain-text labels (no raw emoji glyphs)
}

// MatchCardPlayer is one player row on the post-match PNG graphic.
type MatchCardPlayer struct {
	Name      string
	IsCaptain bool
	NewMMR    int
	Delta     int
	IsMVP     bool
	IsSVP     bool
}

// MatchCardData carries all fields rendered onto the post-match PNG graphic.
type MatchCardData struct {
	MatchID    int
	Winner     string // domain.TeamA or domain.TeamB
	TeamAAvg   int
	TeamBAvg   int
	TeamA      []MatchCardPlayer
	TeamB      []MatchCardPlayer
	IsUpset    bool
	HypeNote   string
	DateString string
}

var (
	fontsOnce   sync.Once
	fontRegular *opentype.Font
	fontBold    *opentype.Font
	fontsErr    error
)

func loadCardFonts() (*opentype.Font, *opentype.Font, error) {
	fontsOnce.Do(func() {
		fontRegular, fontsErr = opentype.Parse(goregular.TTF)
		if fontsErr != nil {
			return
		}
		fontBold, fontsErr = opentype.Parse(gobold.TTF)
	})
	return fontRegular, fontBold, fontsErr
}

func makeFace(f *opentype.Font, size float64) (font.Face, error) {
	return opentype.NewFace(f, &opentype.FaceOptions{
		Size:    size,
		DPI:     72,
		Hinting: font.HintingFull,
	})
}

var (
	cBgDark      = color.RGBA{11, 14, 23, 255}
	cCardSurface = color.RGBA{20, 25, 42, 255}
	cCardDeep    = color.RGBA{15, 19, 32, 255}
	cBorder      = color.RGBA{40, 49, 78, 255}
	cTextMain    = color.RGBA{248, 250, 252, 255}
	cTextMuted   = color.RGBA{148, 163, 184, 255}
	cWinGreen    = color.RGBA{34, 197, 94, 255}
	cLossRed     = color.RGBA{239, 68, 68, 255}
	cGold        = color.RGBA{250, 204, 21, 255}
	cSilver      = color.RGBA{203, 213, 225, 255}
	cFireOrange  = color.RGBA{251, 146, 60, 255}
	cTeamBlue    = color.RGBA{56, 189, 248, 255}
	cTeamRed     = color.RGBA{248, 113, 113, 255}
)

func tierAccentColor(t domain.Tier) color.RGBA {
	switch t {
	case domain.TierSS:
		return color.RGBA{250, 204, 21, 255} // Gold
	case domain.TierS:
		return color.RGBA{192, 132, 252, 255} // Neon purple
	case domain.TierA:
		return color.RGBA{56, 189, 248, 255} // Electric blue
	case domain.TierB:
		return color.RGBA{52, 211, 153, 255} // Emerald
	case domain.TierC:
		return color.RGBA{203, 213, 225, 255} // Silver
	case domain.TierD:
		return color.RGBA{245, 158, 11, 255} // Amber/Bronze
	case domain.TierF:
		return color.RGBA{239, 68, 68, 255} // Red
	default:
		return color.RGBA{148, 163, 184, 255}
	}
}

func tierShortTitle(t domain.Tier) string {
	switch t {
	case domain.TierSS:
		return "SS-TIER  ELITE"
	case domain.TierS:
		return "S-TIER"
	case domain.TierA:
		return "A-TIER"
	case domain.TierB:
		return "B-TIER"
	case domain.TierC:
		return "C-TIER"
	case domain.TierD:
		return "D-TIER"
	case domain.TierF:
		return "F-TIER"
	default:
		return "UNRANKED"
	}
}

// RenderProfileCard renders a 920x540 dark esports PNG profile card.
func RenderProfileCard(data ProfileCardData) ([]byte, error) {
	reg, bold, err := loadCardFonts()
	if err != nil {
		return nil, fmt.Errorf("cards: failed to load fonts: %w", err)
	}

	const W, H = 920, 540
	img := image.NewRGBA(image.Rect(0, 0, W, H))
	accent := tierAccentColor(data.Tier)

	// Base background + subtle vertical glow from accent color.
	fillBackground(img, cBgDark, accent)
	// Top accent bar.
	draw.Draw(img, image.Rect(0, 0, W, 5), &image.Uniform{accent}, image.Point{}, draw.Src)

	fTitle, _ := makeFace(bold, 32)
	fBigNum, _ := makeFace(bold, 38)
	fStatVal, _ := makeFace(bold, 24)
	fLabel, _ := makeFace(bold, 12)
	fBody, _ := makeFace(reg, 15)
	fBodyBold, _ := makeFace(bold, 15)
	fSmall, _ := makeFace(reg, 13)
	defer closeFaces(fTitle, fBigNum, fStatVal, fLabel, fBody, fBodyBold, fSmall)

	// --- HEADER ---
	kicker := "VALHALLA RANKED PASSPORT"
	if tag := strings.TrimSpace(data.CustomTagline); tag != "" {
		kicker = "VALHALLA RANKED  ·  " + strings.ToUpper(truncateRunes(tag, 36))
	}
	drawText(img, fLabel, 32, 34, kicker, accent)
	drawText(img, fTitle, 32, 72, truncateRunes(data.PlayerName, 22), cTextMain)

	// Tier pill under name.
	tierLabel := tierShortTitle(data.Tier)
	tierW := measureWidth(fLabel, tierLabel) + 24
	fillRoundedRect(img, 32, 84, tierW, 24, 12, blendColor(cBgDark, accent, 0.22))
	strokeRoundedRect(img, 32, 84, tierW, 24, 12, accent)
	drawText(img, fLabel, 44, 100, tierLabel, accent)

	// Optional streak pill next to tier.
	if data.CurrentStreak >= 3 {
		sTxt := fmt.Sprintf("ON FIRE  +%dW", data.CurrentStreak)
		if data.CurrentStreak >= 5 {
			sTxt = fmt.Sprintf("BOUNTY  +%dW", data.CurrentStreak)
		}
		sw := measureWidth(fLabel, sTxt) + 24
		sx := 32 + tierW + 10
		fillRoundedRect(img, sx, 84, sw, 24, 12, blendColor(cBgDark, cFireOrange, 0.22))
		strokeRoundedRect(img, sx, 84, sw, 24, 12, cFireOrange)
		drawText(img, fLabel, sx+12, 100, sTxt, cFireOrange)
	} else if data.CurrentStreak <= -3 {
		sTxt := fmt.Sprintf("COLD  %dL", -data.CurrentStreak)
		sw := measureWidth(fLabel, sTxt) + 24
		sx := 32 + tierW + 10
		fillRoundedRect(img, sx, 84, sw, 24, 12, blendColor(cBgDark, cLossRed, 0.20))
		strokeRoundedRect(img, sx, 84, sw, 24, 12, cLossRed)
		drawText(img, fLabel, sx+12, 100, sTxt, cLossRed)
	}

	// Top-right MMR hero block.
	mmrStr := fmt.Sprintf("%d", data.MMR)
	drawTextRight(img, fBigNum, W-32, 68, mmrStr, accent)
	drawTextRight(img, fLabel, W-32, 92, fmt.Sprintf("MMR  ·  ID #%d", data.PlayerID), cTextMuted)

	// --- KPI ROW (4 cards) ---
	wr := 0.0
	if data.Matches > 0 {
		wr = float64(data.Wins) * 100 / float64(data.Matches)
	}
	kda := float64(data.Kills + data.Assists)
	if data.Deaths > 0 {
		kda = float64(data.Kills+data.Assists) / float64(data.Deaths)
	}

	kpiY, kpiH, gap := 126, 94, 16
	kpiW := (W - 64 - 3*gap) / 4
	wrColor := cWinGreen
	if wr < 45 {
		wrColor = cLossRed
	} else if wr < 55 {
		wrColor = cTeamBlue
	}

	// Card 1: Winrate
	x := 32
	drawCardBox(img, x, kpiY, kpiW, kpiH)
	drawText(img, fLabel, x+16, kpiY+24, "ВИНРЕЙТ", cTextMuted)
	drawText(img, fStatVal, x+16, kpiY+56, fmt.Sprintf("%.1f%%", wr), wrColor)
	// Progress bar
	barW := kpiW - 32
	fillRoundedRect(img, x+16, kpiY+70, barW, 8, 4, cCardDeep)
	fillW := int(float64(barW) * math.Max(0, math.Min(100, wr)) / 100.0)
	if fillW > 0 {
		if fillW < 8 {
			fillW = 8
		}
		fillRoundedRect(img, x+16, kpiY+70, fillW, 8, 4, wrColor)
	}

	// Card 2: KDA
	x += kpiW + gap
	drawCardBox(img, x, kpiY, kpiW, kpiH)
	drawText(img, fLabel, x+16, kpiY+24, "KDA", cTextMuted)
	drawText(img, fStatVal, x+16, kpiY+56, fmt.Sprintf("%.2f", kda), cTextMain)
	drawText(img, fSmall, x+16, kpiY+78, fmt.Sprintf("%d / %d / %d", data.Kills, data.Deaths, data.Assists), cTextMuted)

	// Card 3: Matches
	x += kpiW + gap
	drawCardBox(img, x, kpiY, kpiW, kpiH)
	drawText(img, fLabel, x+16, kpiY+24, "МАТЧИ (СЕЗОН)", cTextMuted)
	drawText(img, fStatVal, x+16, kpiY+56, fmt.Sprintf("%d", data.Matches), cTextMain)
	drawText(img, fSmall, x+16, kpiY+78, fmt.Sprintf("%dW  ·  %dL", data.Wins, data.Losses), cTextMuted)

	// Card 4: Medals
	x += kpiW + gap
	drawCardBox(img, x, kpiY, kpiW, kpiH)
	drawText(img, fLabel, x+16, kpiY+24, "МЕДАЛИ", cTextMuted)
	drawText(img, fStatVal, x+16, kpiY+56, fmt.Sprintf("MVP %d", data.MVP), cGold)
	drawText(img, fSmall, x+16, kpiY+78, fmt.Sprintf("SVPG: %d", data.SVP), cSilver)

	// --- MIDDLE SECTION: Sparkline (left) + Form & Rivalry (right) ---
	midY, midH := 236, 206
	leftW := 520
	rightX := 32 + leftW + gap
	rightW := W - 32 - rightX

	// Left: MMR Sparkline Chart
	drawCardBox(img, 32, midY, leftW, midH)
	drawText(img, fLabel, 48, midY+24, "ДИНАМИКА MMR", cTextMuted)
	drawSparkline(img, 48, midY+40, leftW-32, midH-60, data.MMRPoints, accent, fSmall)

	// Right: Recent Form + Best Duo + Nemesis
	drawCardBox(img, rightX, midY, rightW, midH)
	drawText(img, fLabel, rightX+16, midY+24, "ПОСЛЕДНИЕ ИГРЫ", cTextMuted)

	formY := midY + 36
	if len(data.RecentForm) == 0 {
		drawText(img, fSmall, rightX+16, formY+18, "Нет сыгранных матчей", cTextMuted)
	} else {
		fx := rightX + 16
		for _, won := range data.RecentForm {
			if fx+30 > rightX+rightW-12 {
				break
			}
			bg := cLossRed
			ch := "L"
			if won {
				bg = cWinGreen
				ch = "W"
			}
			fillRoundedRect(img, fx, formY, 28, 24, 6, blendColor(cCardSurface, bg, 0.28))
			strokeRoundedRect(img, fx, formY, 28, 24, 6, bg)
			drawTextCentered(img, fLabel, fx+14, formY+16, ch, bg)
			fx += 34
		}
	}

	// Best Duo
	drawText(img, fLabel, rightX+16, midY+92, "ЛУЧШИЙ ДУО", cWinGreen)
	duoTxt := data.BestDuo
	if duoTxt == "" {
		duoTxt = "Нужно 2+ игры вместе"
	}
	drawText(img, fBody, rightX+16, midY+112, truncateRunes(duoTxt, 32), cTextMain)

	// Nemesis
	drawText(img, fLabel, rightX+16, midY+142, "ГЛАВНЫЙ ВРАГ (NEMESIS)", cLossRed)
	nemTxt := data.Nemesis
	if nemTxt == "" {
		nemTxt = "Пока никто не одолел"
	}
	drawText(img, fBody, rightX+16, midY+162, truncateRunes(nemTxt, 32), cTextMain)

	if data.BestWinStreak >= 2 {
		drawText(img, fSmall, rightX+16, midY+190, fmt.Sprintf("Лучшая серия: %d побед подряд", data.BestWinStreak), cGold)
	}

	// --- BOTTOM BAR: Circular Hero Portraits + Badges ---
	botY, botH := 456, 62
	drawCardBox(img, 32, botY, W-64, botH)

	bx := 48
	if len(data.HeroSlots) > 0 {
		maxSlots := 3
		if len(data.HeroSlots) < maxSlots {
			maxSlots = len(data.HeroSlots)
		}
		slotW := 176
		for idx := 0; idx < maxSlots; idx++ {
			hs := data.HeroSlots[idx]
			sx := bx + idx*slotW
			cx := sx + 22
			cy := botY + botH/2
			portrait := LoadHeroPortrait(hs.Name)
			drawCircularPortrait(img, portrait, cx, cy, 20, accent)

			drawText(img, fBodyBold, sx+50, botY+28, truncateRunes(hs.Name, 12), cTextMain)
			sub := hs.Subtitle
			if sub == "" {
				sub = "МЕЙН"
			}
			drawText(img, fSmall, sx+50, botY+46, truncateRunes(sub, 16), cTextMuted)
		}
		bx = 48 + maxSlots*slotW + 8
	}

	if len(data.Badges) > 0 {
		px := bx
		for _, badge := range data.Badges {
			clean := strings.ToUpper(strings.TrimSpace(badge))
			if clean == "" {
				continue
			}
			pw := measureWidth(fLabel, clean) + 20
			if px+pw > W-44 {
				break
			}
			fillRoundedRect(img, px, botY+19, pw, 24, 12, blendColor(cCardSurface, cGold, 0.16))
			strokeRoundedRect(img, px, botY+19, pw, 24, 12, blendColor(cBorder, cGold, 0.6))
			drawText(img, fLabel, px+10, botY+35, clean, cGold)
			px += pw + 8
		}
	} else if len(data.HeroSlots) == 0 {
		drawText(img, fSmall, 48, botY+36, "VALHALLA MIX LEAGUE  ·  Укажи любимых героев через /heroes и играй миксы на трибуне!", cTextMuted)
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, fmt.Errorf("cards: png encode failed: %w", err)
	}
	return buf.Bytes(), nil
}

// RenderMatchResultCard renders a 960x540 post-match summary PNG with MMR deltas,
// MVP/SVP badges, and an optional UPSET highlight.
func RenderMatchResultCard(data MatchCardData) ([]byte, error) {
	reg, bold, err := loadCardFonts()
	if err != nil {
		return nil, fmt.Errorf("cards: failed to load fonts: %w", err)
	}

	const W, H = 960, 540
	img := image.NewRGBA(image.Rect(0, 0, W, H))

	accent := cTeamBlue
	winnerLabel := "TEAM A VICTORY"
	if data.Winner == domain.TeamB {
		accent = cTeamRed
		winnerLabel = "TEAM B VICTORY"
	}
	if data.IsUpset {
		accent = cGold
	}

	fillBackground(img, cBgDark, accent)
	draw.Draw(img, image.Rect(0, 0, W, 6), &image.Uniform{accent}, image.Point{}, draw.Src)

	fTitle, _ := makeFace(bold, 30)
	fTeamHdr, _ := makeFace(bold, 20)
	fLabel, _ := makeFace(bold, 12)
	fRowName, _ := makeFace(bold, 16)
	fRowMMR, _ := makeFace(reg, 15)
	fDelta, _ := makeFace(bold, 14)
	fSmall, _ := makeFace(reg, 13)
	defer closeFaces(fTitle, fTeamHdr, fLabel, fRowName, fRowMMR, fDelta, fSmall)

	// Header
	drawText(img, fLabel, 32, 34, "VALHALLA MIX LEAGUE  ·  ИТОГИ МАТЧА", accent)
	drawText(img, fTitle, 32, 72, fmt.Sprintf("МАТЧ #%d  —  %s", data.MatchID, winnerLabel), cTextMain)

	if data.DateString != "" {
		drawTextRight(img, fSmall, W-32, 34, data.DateString, cTextMuted)
	}
	if data.IsUpset {
		uTxt := "UPSET!"
		uw := measureWidth(fTeamHdr, uTxt) + 28
		fillRoundedRect(img, W-32-uw, 46, uw, 32, 16, blendColor(cBgDark, cGold, 0.24))
		strokeRoundedRect(img, W-32-uw, 46, uw, 32, 16, cGold)
		drawTextCentered(img, fTeamHdr, W-32-uw/2, 69, uTxt, cGold)
	}

	// Two team panels side by side.
	panelY, panelH, gap := 98, 360, 22
	panelW := (W - 64 - gap) / 2

	drawTeamPanel := func(px int, title string, avg int, teamColor color.RGBA, isWinner bool, players []MatchCardPlayer) {
		fillRoundedRect(img, px, panelY, panelW, panelH, 14, cCardSurface)
		borderCol := cBorder
		if isWinner {
			borderCol = cGold
		}
		strokeRoundedRect(img, px, panelY, panelW, panelH, 14, borderCol)
		// Colored header accent strip inside panel
		fillRoundedRect(img, px+14, panelY+14, 6, 36, 3, teamColor)
		drawText(img, fTeamHdr, px+30, panelY+36, title, teamColor)
		drawText(img, fSmall, px+30, panelY+52, fmt.Sprintf("Средний MMR: %d", avg), cTextMuted)

		badgeTxt := "DEFEAT"
		badgeCol := cTextMuted
		if isWinner {
			badgeTxt = "WINNER"
			badgeCol = cGold
		}
		bw := measureWidth(fLabel, badgeTxt) + 20
		fillRoundedRect(img, px+panelW-16-bw, panelY+20, bw, 24, 12, blendColor(cCardSurface, badgeCol, 0.20))
		strokeRoundedRect(img, px+panelW-16-bw, panelY+20, bw, 24, 12, badgeCol)
		drawTextCentered(img, fLabel, px+panelW-16-bw/2, panelY+36, badgeTxt, badgeCol)

		// Divider
		draw.Draw(img, image.Rect(px+16, panelY+66, px+panelW-16, panelY+67), &image.Uniform{cBorder}, image.Point{}, draw.Src)

		// 5 Player rows
		rowY := panelY + 80
		rowH := 52
		for idx, p := range players {
			if idx >= 5 {
				break
			}
			ry := rowY + idx*rowH
			fillRoundedRect(img, px+16, ry, panelW-32, 44, 8, cCardDeep)

			nameX := px + 28
			if p.IsCaptain {
				fillRoundedRect(img, nameX, ry+12, 22, 20, 5, blendColor(cCardDeep, cGold, 0.25))
				drawTextCentered(img, fLabel, nameX+11, ry+26, "C", cGold)
				nameX += 30
			}

			drawText(img, fRowName, nameX, ry+28, truncateRunes(p.Name, 17), cTextMain)

			// Optional MVP / SVP pill
			if p.IsMVP || p.IsSVP {
				mTxt := "MVP"
				mCol := cGold
				if p.IsSVP && !p.IsMVP {
					mTxt = "SVP"
					mCol = cSilver
				}
				mw := measureWidth(fLabel, mTxt) + 14
				mx := px + panelW - 148 - mw
				fillRoundedRect(img, mx, ry+12, mw, 20, 10, blendColor(cCardDeep, mCol, 0.24))
				strokeRoundedRect(img, mx, ry+12, mw, 20, 10, mCol)
				drawTextCentered(img, fLabel, mx+mw/2, ry+26, mTxt, mCol)
			}

			// Delta pill + new MMR on right
			deltaStr := fmt.Sprintf("%+d", p.Delta)
			dCol := cTextMuted
			if p.Delta > 0 {
				dCol = cWinGreen
			} else if p.Delta < 0 {
				dCol = cLossRed
			}
			dw := 52
			dx := px + panelW - 24 - dw
			fillRoundedRect(img, dx, ry+10, dw, 24, 6, blendColor(cCardDeep, dCol, 0.20))
			drawTextCentered(img, fDelta, dx+dw/2, ry+27, deltaStr, dCol)

			if p.NewMMR > 0 {
				drawTextRight(img, fRowMMR, dx-10, ry+27, fmt.Sprintf("%d", p.NewMMR), cTextMuted)
			}
		}
	}

	drawTeamPanel(32, "TEAM A", data.TeamAAvg, cTeamBlue, data.Winner == domain.TeamA, data.TeamA)
	drawTeamPanel(32+panelW+gap, "TEAM B", data.TeamBAvg, cTeamRed, data.Winner == domain.TeamB, data.TeamB)

	// Footer strip
	footY := 474
	drawCardBox(img, 32, footY, W-64, 44)
	footerText := data.HypeNote
	if footerText == "" {
		footerText = "VALHALLA MIX LEAGUE  ·  Рейтинг и ранги обновлены автоматически"
	}
	drawText(img, fSmall, 48, footY+27, truncateRunes(footerText, 85), cTextMuted)
	drawTextRight(img, fLabel, W-48, footY+27, "VALHALLA", accent)

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, fmt.Errorf("cards: png encode failed: %w", err)
	}
	return buf.Bytes(), nil
}

// LeaderboardRow is one player row on the Top-10 PNG leaderboard graphic.
type LeaderboardRow struct {
	Rank    int
	Name    string
	Tier    domain.Tier
	MMR     int
	WinRate float64
	KDA     float64
	Matches int
	MVP     int
	Streak  int
}

// LeaderboardCardData carries the data rendered onto the 960x760 Top-10 PNG.
type LeaderboardCardData struct {
	Title    string
	Subtitle string
	Rows     []LeaderboardRow
}

// RenderLeaderboardCard renders a 960x760 dark esports Top-10 leaderboard PNG.
func RenderLeaderboardCard(data LeaderboardCardData) ([]byte, error) {
	reg, bold, err := loadCardFonts()
	if err != nil {
		return nil, fmt.Errorf("cards: failed to load fonts: %w", err)
	}

	const W, H = 960, 760
	img := image.NewRGBA(image.Rect(0, 0, W, H))
	fillBackground(img, cBgDark, cGold)
	draw.Draw(img, image.Rect(0, 0, W, 6), &image.Uniform{cGold}, image.Point{}, draw.Src)

	fTitle, _ := makeFace(bold, 30)
	fLabel, _ := makeFace(bold, 12)
	fRowBold, _ := makeFace(bold, 16)
	fRowNum, _ := makeFace(bold, 17)
	fRowReg, _ := makeFace(reg, 15)
	fSmall, _ := makeFace(reg, 13)
	defer closeFaces(fTitle, fLabel, fRowBold, fRowNum, fRowReg, fSmall)

	// Header
	drawText(img, fLabel, 32, 34, "VALHALLA RANKED SEASON  ·  ТАБЛИЦА ЛИДЕРОВ", cGold)
	title := data.Title
	if title == "" {
		title = "ТОП-10 — РЕЙТИНГ MMR"
	}
	drawText(img, fTitle, 32, 72, title, cTextMain)
	if data.Subtitle != "" {
		drawTextRight(img, fSmall, W-32, 70, data.Subtitle, cTextMuted)
	}

	// Column headers
	colY := 106
	drawText(img, fLabel, 48, colY, "#", cTextMuted)
	drawText(img, fLabel, 102, colY, "ИГРОК", cTextMuted)
	drawTextCentered(img, fLabel, 470, colY, "ТИР", cTextMuted)
	drawTextRight(img, fLabel, 610, colY, "MMR", cTextMuted)
	drawTextRight(img, fLabel, 712, colY, "WR%", cTextMuted)
	drawTextRight(img, fLabel, 808, colY, "KDA", cTextMuted)
	drawTextRight(img, fLabel, 916, colY, "ИГРЫ / MVP", cTextMuted)
	draw.Draw(img, image.Rect(32, colY+10, W-32, colY+11), &image.Uniform{cBorder}, image.Point{}, draw.Src)

	// Up to 10 rows
	startY := 126
	rowH := 50
	stepY := 58

	cBronze := color.RGBA{217, 119, 6, 255}
	for idx, row := range data.Rows {
		if idx >= 10 {
			break
		}
		ry := startY + idx*stepY

		bg := cCardSurface
		border := cBorder
		rankCol := cTextMuted
		switch row.Rank {
		case 1:
			bg = blendColor(cCardSurface, cGold, 0.14)
			border = cGold
			rankCol = cGold
		case 2:
			bg = blendColor(cCardSurface, cSilver, 0.10)
			border = cSilver
			rankCol = cSilver
		case 3:
			bg = blendColor(cCardSurface, cBronze, 0.12)
			border = cBronze
			rankCol = cBronze
		default:
			if idx%2 == 1 {
				bg = cCardDeep
			}
		}

		fillRoundedRect(img, 32, ry, W-64, rowH, 10, bg)
		strokeRoundedRect(img, 32, ry, W-64, rowH, 10, border)

		// Rank badge
		drawTextCentered(img, fRowNum, 56, ry+31, fmt.Sprintf("#%d", row.Rank), rankCol)

		// Player name + optional ON FIRE pill
		nameText := truncateRunes(row.Name, 20)
		drawText(img, fRowBold, 102, ry+31, nameText, cTextMain)
		if row.Streak >= 3 {
			sTxt := fmt.Sprintf("+%dW", row.Streak)
			sx := 102 + measureWidth(fRowBold, nameText) + 10
			sw := measureWidth(fLabel, sTxt) + 16
			if sx+sw < 430 {
				fillRoundedRect(img, sx, ry+14, sw, 22, 11, blendColor(bg, cFireOrange, 0.25))
				strokeRoundedRect(img, sx, ry+14, sw, 22, 11, cFireOrange)
				drawTextCentered(img, fLabel, sx+sw/2, ry+29, sTxt, cFireOrange)
			}
		}

		// Tier pill (SS / S / A / B / C / D / F)
		tCol := tierAccentColor(row.Tier)
		tLabel := string(row.Tier)
		if tLabel == "" || row.Tier == domain.TierUnranked {
			tLabel = "-"
		}
		tw := 44
		fillRoundedRect(img, 470-tw/2, ry+13, tw, 24, 8, blendColor(bg, tCol, 0.22))
		strokeRoundedRect(img, 470-tw/2, ry+13, tw, 24, 8, tCol)
		drawTextCentered(img, fLabel, 470, ry+29, tLabel, tCol)

		// MMR
		drawTextRight(img, fRowNum, 610, ry+31, fmt.Sprintf("%d", row.MMR), tCol)

		// WR%
		wrCol := cTextMain
		if row.WinRate >= 60 {
			wrCol = cWinGreen
		} else if row.WinRate < 45 {
			wrCol = cLossRed
		}
		drawTextRight(img, fRowReg, 712, ry+31, fmt.Sprintf("%.0f%%", row.WinRate), wrCol)

		// KDA
		drawTextRight(img, fRowReg, 808, ry+31, fmt.Sprintf("%.2f", row.KDA), cTextMain)

		// Matches & MVP
		gmText := fmt.Sprintf("%d игр", row.Matches)
		if row.MVP > 0 {
			gmText = fmt.Sprintf("%d · %d MVP", row.Matches, row.MVP)
		}
		drawTextRight(img, fSmall, 916, ry+31, gmText, cTextMuted)
	}

	// Footer
	drawText(img, fSmall, 32, H-22, "VALHALLA MIX LEAGUE  ·  Тиры: SS (2200+) · S (1800+) · A (1500+) · B (1250+) · C (1000+) · D (750+) · F", cTextMuted)

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, fmt.Errorf("cards: leaderboard png encode failed: %w", err)
	}
	return buf.Bytes(), nil
}

// =====================================================================
// Drawing primitives
// =====================================================================

func fillBackground(img *image.RGBA, base, accent color.RGBA) {
	b := img.Bounds()
	w, h := float64(b.Dx()), float64(b.Dy())
	for y := b.Min.Y; y < b.Max.Y; y++ {
		ty := 1.0 - float64(y)/h
		for x := b.Min.X; x < b.Max.X; x++ {
			tx := 1.0 - float64(x)/w
			glow := math.Pow(ty, 2.2) * (0.06 + 0.08*tx)
			img.SetRGBA(x, y, blendColor(base, accent, glow))
		}
	}
}

func drawCardBox(img *image.RGBA, x, y, w, h int) {
	fillRoundedRect(img, x, y, w, h, 12, cCardSurface)
	strokeRoundedRect(img, x, y, w, h, 12, cBorder)
}

func drawSparkline(img *image.RGBA, x, y, w, h int, points []int, accent color.RGBA, fSmall font.Face) {
	// Inner chart area
	fillRoundedRect(img, x, y, w, h, 8, cCardDeep)

	if len(points) < 2 {
		drawTextCentered(img, fSmall, x+w/2, y+h/2+4, "Сыграйте больше матчей для графика MMR", cTextMuted)
		return
	}

	minV, maxV := points[0], points[0]
	for _, v := range points {
		if v < minV {
			minV = v
		}
		if v > maxV {
			maxV = v
		}
	}
	if maxV == minV {
		maxV += 20
		minV -= 20
	}
	span := float64(maxV - minV)

	padL, padR, padT, padB := 46, 18, 22, 22
	plotW := w - padL - padR
	plotH := h - padT - padB
	if plotW <= 10 || plotH <= 10 {
		return
	}

	// Horizontal grid lines (3 levels)
	gridCol := color.RGBA{30, 37, 60, 255}
	for i := 0; i <= 2; i++ {
		gy := y + padT + i*plotH/2
		draw.Draw(img, image.Rect(x+padL, gy, x+w-padR, gy+1), &image.Uniform{gridCol}, image.Point{}, draw.Src)
		val := maxV - int(math.Round(span*float64(i)/2.0))
		drawTextRight(img, fSmall, x+padL-6, gy+4, fmt.Sprintf("%d", val), cTextMuted)
	}

	// Compute coordinates
	coords := make([]image.Point, len(points))
	for i, v := range points {
		px := x + padL + int(math.Round(float64(i)*float64(plotW)/float64(len(points)-1)))
		py := y + padT + int(math.Round(float64(maxV-v)/span*float64(plotH)))
		coords[i] = image.Point{X: px, Y: py}
	}

	// Soft area fill beneath the curve
	baseY := y + padT + plotH
	for i := 0; i < len(coords)-1; i++ {
		p0, p1 := coords[i], coords[i+1]
		dx := p1.X - p0.X
		if dx <= 0 {
			continue
		}
		for px := p0.X; px <= p1.X; px++ {
			t := float64(px-p0.X) / float64(dx)
			topY := int(math.Round(float64(p0.Y) + t*float64(p1.Y-p0.Y)))
			for py := topY; py <= baseY; py++ {
				fade := 0.22 * (1.0 - float64(py-topY)/math.Max(1, float64(baseY-topY+1)))
				cur := img.RGBAAt(px, py)
				img.SetRGBA(px, py, blendColor(cur, accent, fade))
			}
		}
	}

	// Line segments
	for i := 0; i < len(coords)-1; i++ {
		drawThickLine(img, coords[i].X, coords[i].Y, coords[i+1].X, coords[i+1].Y, 2.5, accent)
	}

	// Nodes
	for i, pt := range coords {
		r := 3
		col := accent
		if i == len(coords)-1 {
			r = 5
			col = cTextMain
		}
		fillCircle(img, pt.X, pt.Y, r, col)
	}
}

func fillRoundedRect(img *image.RGBA, x, y, w, h, r int, col color.RGBA) {
	if w <= 0 || h <= 0 {
		return
	}
	if r*2 > w {
		r = w / 2
	}
	if r*2 > h {
		r = h / 2
	}
	r2 := float64(r * r)
	for py := y; py < y+h; py++ {
		for px := x; px < x+w; px++ {
			if insideRounded(px-x, py-y, w, h, r, r2) {
				img.SetRGBA(px, py, col)
			}
		}
	}
}

func strokeRoundedRect(img *image.RGBA, x, y, w, h, r int, col color.RGBA) {
	if w <= 2 || h <= 2 {
		return
	}
	if r*2 > w {
		r = w / 2
	}
	if r*2 > h {
		r = h / 2
	}
	rOuter2 := float64(r * r)
	rInner := r - 1
	if rInner < 0 {
		rInner = 0
	}
	rInner2 := float64(rInner * rInner)

	for py := y; py < y+h; py++ {
		for px := x; px < x+w; px++ {
			lx, ly := px-x, py-y
			if !insideRounded(lx, ly, w, h, r, rOuter2) {
				continue
			}
			if !insideRounded(lx-1, ly-1, w-2, h-2, rInner, rInner2) {
				img.SetRGBA(px, py, col)
			}
		}
	}
}

func insideRounded(lx, ly, w, h, r int, r2 float64) bool {
	if lx < 0 || ly < 0 || lx >= w || ly >= h {
		return false
	}
	if lx >= r && lx < w-r {
		return true
	}
	if ly >= r && ly < h-r {
		return true
	}
	cx := r
	if lx >= w-r {
		cx = w - r - 1
	}
	cy := r
	if ly >= h-r {
		cy = h - r - 1
	}
	dx := float64(lx - cx)
	dy := float64(ly - cy)
	return dx*dx+dy*dy <= r2
}

func drawThickLine(img *image.RGBA, x0, y0, x1, y1 int, width float64, col color.RGBA) {
	dx := float64(x1 - x0)
	dy := float64(y1 - y0)
	steps := int(math.Ceil(math.Hypot(dx, dy)))
	if steps == 0 {
		fillCircle(img, x0, y0, int(width), col)
		return
	}
	r := int(math.Ceil(width / 2))
	for i := 0; i <= steps; i++ {
		t := float64(i) / float64(steps)
		px := int(math.Round(float64(x0) + dx*t))
		py := int(math.Round(float64(y0) + dy*t))
		fillCircle(img, px, py, r, col)
	}
}

func fillCircle(img *image.RGBA, cx, cy, r int, col color.RGBA) {
	b := img.Bounds()
	r2 := r * r
	for dy := -r; dy <= r; dy++ {
		py := cy + dy
		if py < b.Min.Y || py >= b.Max.Y {
			continue
		}
		for dx := -r; dx <= r; dx++ {
			px := cx + dx
			if px < b.Min.X || px >= b.Max.X {
				continue
			}
			if dx*dx+dy*dy <= r2 {
				img.SetRGBA(px, py, col)
			}
		}
	}
}

// drawCircularPortrait renders src cropped and bilinearly scaled into a circle
// centered at (cx, cy) with a 2px accent ring. Falls back to a clean emblem if
// src is nil.
func drawCircularPortrait(dst *image.RGBA, src image.Image, cx, cy, radius int, ring color.RGBA) {
	fillCircle(dst, cx, cy, radius+2, ring)
	fillCircle(dst, cx, cy, radius, cCardDeep)
	if src == nil {
		return
	}

	sb := src.Bounds()
	sw, sh := float64(sb.Dx()), float64(sb.Dy())
	if sw <= 0 || sh <= 0 {
		return
	}

	db := dst.Bounds()
	diam := float64(radius * 2)
	r2 := float64(radius * radius)

	for dy := -radius; dy <= radius; dy++ {
		py := cy + dy
		if py < db.Min.Y || py >= db.Max.Y {
			continue
		}
		for dx := -radius; dx <= radius; dx++ {
			px := cx + dx
			if px < db.Min.X || px >= db.Max.X {
				continue
			}
			if float64(dx*dx+dy*dy) > r2 {
				continue
			}
			u := (float64(dx+radius) + 0.5) / diam * sw
			v := (float64(dy+radius) + 0.5) / diam * sh
			sc := sampleBilinear(src, sb, u, v)
			if sc.A == 0 {
				continue
			}
			alpha := float64(sc.A) / 255.0
			cur := dst.RGBAAt(px, py)
			dst.SetRGBA(px, py, blendColor(cur, color.RGBA{sc.R, sc.G, sc.B, 255}, alpha))
		}
	}
}

func sampleBilinear(src image.Image, b image.Rectangle, u, v float64) color.NRGBA {
	x0 := int(math.Floor(u - 0.5))
	y0 := int(math.Floor(v - 0.5))
	fx := (u - 0.5) - float64(x0)
	fy := (v - 0.5) - float64(y0)

	clampX := func(x int) int {
		if x < 0 {
			return 0
		}
		if x >= b.Dx() {
			return b.Dx() - 1
		}
		return x
	}
	clampY := func(y int) int {
		if y < 0 {
			return 0
		}
		if y >= b.Dy() {
			return b.Dy() - 1
		}
		return y
	}

	c00 := color.NRGBAModel.Convert(src.At(b.Min.X+clampX(x0), b.Min.Y+clampY(y0))).(color.NRGBA)
	c10 := color.NRGBAModel.Convert(src.At(b.Min.X+clampX(x0+1), b.Min.Y+clampY(y0))).(color.NRGBA)
	c01 := color.NRGBAModel.Convert(src.At(b.Min.X+clampX(x0), b.Min.Y+clampY(y0+1))).(color.NRGBA)
	c11 := color.NRGBAModel.Convert(src.At(b.Min.X+clampX(x0+1), b.Min.Y+clampY(y0+1))).(color.NRGBA)

	lerp := func(a, b, c, d uint8) uint8 {
		top := float64(a)*(1-fx) + float64(b)*fx
		bot := float64(c)*(1-fx) + float64(d)*fx
		return uint8(math.Round(top*(1-fy) + bot*fy))
	}
	return color.NRGBA{
		R: lerp(c00.R, c10.R, c01.R, c11.R),
		G: lerp(c00.G, c10.G, c01.G, c11.G),
		B: lerp(c00.B, c10.B, c01.B, c11.B),
		A: lerp(c00.A, c10.A, c01.A, c11.A),
	}
}

func blendColor(bg, fg color.RGBA, alpha float64) color.RGBA {
	if alpha <= 0 {
		return bg
	}
	if alpha >= 1 {
		return fg
	}
	return color.RGBA{
		R: uint8(float64(bg.R)*(1-alpha) + float64(fg.R)*alpha),
		G: uint8(float64(bg.G)*(1-alpha) + float64(fg.G)*alpha),
		B: uint8(float64(bg.B)*(1-alpha) + float64(fg.B)*alpha),
		A: 255,
	}
}

func measureWidth(face font.Face, text string) int {
	if face == nil {
		return 0
	}
	return font.MeasureString(face, text).Ceil()
}

func drawText(img *image.RGBA, face font.Face, x, y int, text string, col color.RGBA) {
	if face == nil || text == "" {
		return
	}
	d := &font.Drawer{
		Dst:  img,
		Src:  image.NewUniform(col),
		Face: face,
		Dot:  fixed.P(x, y),
	}
	d.DrawString(text)
}

func drawTextRight(img *image.RGBA, face font.Face, rightX, y int, text string, col color.RGBA) {
	w := measureWidth(face, text)
	drawText(img, face, rightX-w, y, text, col)
}

func drawTextCentered(img *image.RGBA, face font.Face, centerX, y int, text string, col color.RGBA) {
	w := measureWidth(face, text)
	drawText(img, face, centerX-w/2, y, text, col)
}

func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	runes := []rune(s)
	if max <= 1 {
		return string(runes[:max])
	}
	return string(runes[:max-1]) + "…"
}

func closeFaces(faces ...font.Face) {
	for _, f := range faces {
		if f != nil {
			_ = f.Close()
		}
	}
}
