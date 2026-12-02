package discord

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math/big"
	"strings"
	"sync"
	"time"

	"blackwatch/internal/application"

	"github.com/bwmarrin/discordgo"
)

const (
	quizHintPrefix   = "quiz_hint_"
	quizRevealPrefix = "quiz_reveal_"
	quizTTL          = 10 * time.Minute
)

type quizMode int

const (
	quizModeZoom quizMode = iota
	quizModePixel
	quizModeSilhouette
)

func (m quizMode) label() string {
	switch m {
	case quizModeZoom:
		return "🔍 Фрагмент портрета"
	case quizModePixel:
		return "🟦 Пикселизация"
	default:
		return "🌑 Силуэт"
	}
}

type activeQuiz struct {
	hero      HeroAsset
	mode      quizMode
	startedAt time.Time
}

type quizStore struct {
	mu      sync.Mutex
	byChan  map[string]*activeQuiz
}

func newQuizStore() *quizStore {
	return &quizStore{byChan: make(map[string]*activeQuiz)}
}

func (b *Bot) newGuessCommand() *discordgo.ApplicationCommand {
	return &discordgo.ApplicationCommand{
		Name:        "guess",
		Description: "Мини-игра: угадай героя MLBB по фрагменту / силуэту (+30 ValCoins)",
	}
}

func (b *Bot) RegisterQuizHandlers() {
	b.session.AddHandler(b.wrapRecover(b.onQuizComponent))
}

func (b *Bot) startQuizScheduler() {
	if b.cfg == nil || b.cfg.QuizChannelID == "" || b.cfg.QuizIntervalMin <= 0 {
		return
	}
	interval := time.Duration(b.cfg.QuizIntervalMin) * time.Minute
	b.logger.Info("quiz: auto-drop enabled in channel %s every %s", b.cfg.QuizChannelID, interval)

	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-b.ctx.Done():
				return
			case <-ticker.C:
				b.dropAutoQuiz(b.session, b.cfg.QuizChannelID)
			}
		}
	}()
}

func (b *Bot) dropAutoQuiz(s *discordgo.Session, channelID string) {
	if s == nil || channelID == "" {
		return
	}
	hero, mode, pngBytes, ok := b.prepareNewQuiz(channelID)
	if !ok {
		return
	}
	embed, comps := buildQuizEmbedAndComponents(channelID, mode, hero)
	if _, err := s.ChannelMessageSendComplex(channelID, &discordgo.MessageSend{
		Embeds:     []*discordgo.MessageEmbed{embed},
		Components: comps,
		Files: []*discordgo.File{{
			Name:        "quiz.png",
			ContentType: "image/png",
			Reader:      bytes.NewReader(pngBytes),
		}},
	}); err != nil {
		b.logger.Warn("quiz: auto-drop failed in %s: %v", channelID, err)
	}
}

func (b *Bot) handleGuess(ctx context.Context, s *discordgo.Session, i *discordgo.Interaction) {
	if b.quizzes == nil {
		b.respondMessage(s, i, "⚠️ Викторина не инициализирована.", true)
		return
	}

	b.quizzes.mu.Lock()
	existing := b.quizzes.byChan[i.ChannelID]
	if existing != nil && time.Since(existing.startedAt) < quizTTL {
		b.quizzes.mu.Unlock()
		b.respondMessage(s, i, "⏳ В этом канале уже идёт угадайка! Напишите имя героя в чат или нажмите «Показать ответ».", true)
		return
	}
	b.quizzes.mu.Unlock()

	hero, mode, pngBytes, ok := b.prepareNewQuiz(i.ChannelID)
	if !ok {
		b.respondMessage(s, i, "⚠️ Не удалось загрузить базу портретов героев.", true)
		return
	}

	embed, comps := buildQuizEmbedAndComponents(i.ChannelID, mode, hero)
	b.respond(s, i, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Embeds:     []*discordgo.MessageEmbed{embed},
			Components: comps,
			Files: []*discordgo.File{{
				Name:        "quiz.png",
				ContentType: "image/png",
				Reader:      bytes.NewReader(pngBytes),
			}},
		},
	})
}

func (b *Bot) prepareNewQuiz(channelID string) (HeroAsset, quizMode, []byte, bool) {
	loadHeroCatalog()
	if len(heroList) == 0 {
		return HeroAsset{}, 0, nil, false
	}

	// Try up to 5 random picks in case an icon file is missing.
	for attempt := 0; attempt < 5; attempt++ {
		idx := cryptoRandInt(len(heroList))
		hero := heroList[idx]
		img := LoadHeroPortrait(hero.Name)
		if img == nil {
			continue
		}
		mode := quizMode(cryptoRandInt(3))
		pngBytes, err := RenderHeroQuizImage(img, mode)
		if err != nil {
			continue
		}

		b.quizzes.mu.Lock()
		b.quizzes.byChan[channelID] = &activeQuiz{
			hero:      hero,
			mode:      mode,
			startedAt: time.Now(),
		}
		b.quizzes.mu.Unlock()
		return hero, mode, pngBytes, true
	}
	return HeroAsset{}, 0, nil, false
}

func buildQuizEmbedAndComponents(channelID string, mode quizMode, _ HeroAsset) (*discordgo.MessageEmbed, []discordgo.MessageComponent) {
	embed := &discordgo.MessageEmbed{
		Title: "🧠 УГАДАЙ ГЕРОЯ MLBB!",
		Description: fmt.Sprintf(
			"Режим: **%s**\nНапишите имя героя прямо в этот чат *(на английском или русском)*!\n\n"+
				"🪙 Награда: **+%d ValCoins**",
			mode.label(), application.QuizWinRewardCoins,
		),
		Color: colorPurple,
		Image: &discordgo.MessageEmbedImage{URL: "attachment://quiz.png"},
		Footer: &discordgo.MessageEmbedFooter{
			Text: "Valhalla Mini-Games · База: 133 героя MLBB",
		},
	}

	comps := []discordgo.MessageComponent{
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: "Подсказка", Style: discordgo.SecondaryButton, CustomID: quizHintPrefix + channelID, Emoji: &discordgo.ComponentEmoji{Name: "💡"}},
			discordgo.Button{Label: "Показать ответ", Style: discordgo.DangerButton, CustomID: quizRevealPrefix + channelID, Emoji: &discordgo.ComponentEmoji{Name: "🏳️"}},
		}},
	}
	return embed, comps
}

func (b *Bot) onQuizComponent(s *discordgo.Session, i *discordgo.InteractionCreate) {
	if i.Type != discordgo.InteractionMessageComponent {
		return
	}
	customID := i.MessageComponentData().CustomID
	if !strings.HasPrefix(customID, quizHintPrefix) && !strings.HasPrefix(customID, quizRevealPrefix) {
		return
	}

	ctx, cancel := b.opContext(interactionTimeout)
	defer cancel()
	if !b.guardComponent(ctx, s, i.Interaction) {
		return
	}

	if b.quizzes == nil {
		return
	}

	if strings.HasPrefix(customID, quizHintPrefix) {
		chID := strings.TrimPrefix(customID, quizHintPrefix)
		b.quizzes.mu.Lock()
		q := b.quizzes.byChan[chID]
		b.quizzes.mu.Unlock()
		if q == nil {
			b.respondMessage(s, i.Interaction, "ℹ️ Эта угадайка уже завершена.", true)
			return
		}
		roles := "—"
		if len(q.hero.Roles) > 0 {
			roles = strings.Join(q.hero.Roles, " / ")
		}
		firstChar := string([]rune(q.hero.Name)[:1])
		b.respondMessage(s, i.Interaction, fmt.Sprintf(
			"💡 **Подсказка:** класс **%s**, имя начинается на букву **`%s`**, длина **%d** букв.",
			roles, firstChar, len([]rune(q.hero.Name))), false)
		return
	}

	// Reveal answer & close quiz.
	chID := strings.TrimPrefix(customID, quizRevealPrefix)
	b.quizzes.mu.Lock()
	q := b.quizzes.byChan[chID]
	delete(b.quizzes.byChan, chID)
	b.quizzes.mu.Unlock()
	if q == nil {
		b.respondMessage(s, i.Interaction, "ℹ️ Угадайка уже завершена.", true)
		return
	}

	var files []*discordgo.File
	if fullBytes := encodeFullHeroPortrait(q.hero.Name); len(fullBytes) > 0 {
		files = []*discordgo.File{{Name: "answer.png", ContentType: "image/png", Reader: bytes.NewReader(fullBytes)}}
	}
	embed := &discordgo.MessageEmbed{
		Title:       fmt.Sprintf("🏳️ Это был(а) %s!", q.hero.Name),
		Description: "Никто не угадал. Запускайте новую раунд командой `/guess`!",
		Color:       colorGray,
	}
	if len(files) > 0 {
		embed.Thumbnail = &discordgo.MessageEmbedThumbnail{URL: "attachment://answer.png"}
	}
	b.respond(s, i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{
			Embeds:     []*discordgo.MessageEmbed{embed},
			Components: []discordgo.MessageComponent{},
			Files:      files,
		},
	})
}

// tryHandleQuizGuess checks whether a chat message solves an active hero quiz
// in m.ChannelID. Returns true when the message was handled as a winning guess.
func (b *Bot) tryHandleQuizGuess(ctx context.Context, s *discordgo.Session, m *discordgo.MessageCreate) bool {
	if b.quizzes == nil || m == nil || m.Author == nil {
		return false
	}
	text := strings.TrimSpace(m.Content)
	if text == "" || len([]rune(text)) > 40 {
		return false
	}

	b.quizzes.mu.Lock()
	q := b.quizzes.byChan[m.ChannelID]
	if q == nil {
		b.quizzes.mu.Unlock()
		return false
	}
	if time.Since(q.startedAt) > quizTTL {
		delete(b.quizzes.byChan, m.ChannelID)
		b.quizzes.mu.Unlock()
		return false
	}
	if !matchesHeroGuess(text, q.hero.Name) {
		b.quizzes.mu.Unlock()
		return false
	}
	// Won! Consume the active quiz atomically so two messages can't both claim it.
	hero := q.hero
	delete(b.quizzes.byChan, m.ChannelID)
	b.quizzes.mu.Unlock()

	roundID := int(time.Now().UnixNano() % 2000000000)
	totalWins, credited, bal, err := b.services.Activity.RecordQuizWin(ctx, m.Author.ID, roundID)
	if err != nil {
		b.logger.Warn("quiz: failed to record win for %s: %v", m.Author.ID, err)
	}

	rewardLine := fmt.Sprintf("<@%s> угадал(а) первым! *(Привяжите `/bind`, чтобы получать **+%d 🪙** ValCoins)*",
		m.Author.ID, application.QuizWinRewardCoins)
	if credited {
		rewardLine = fmt.Sprintf("<@%s> угадал(а) первым и получает **+%d 🪙** (баланс: **%d 🪙**) · всего побед: **%d**",
			m.Author.ID, application.QuizWinRewardCoins, bal, totalWins)
	}

	var files []*discordgo.File
	if fullBytes := encodeFullHeroPortrait(hero.Name); len(fullBytes) > 0 {
		files = []*discordgo.File{{Name: "hero.png", ContentType: "image/png", Reader: bytes.NewReader(fullBytes)}}
	}

	embed := &discordgo.MessageEmbed{
		Title:       fmt.Sprintf("🎉 Верно! Это %s!", hero.Name),
		Description: rewardLine,
		Color:       colorGreen,
	}
	if len(files) > 0 {
		embed.Thumbnail = &discordgo.MessageEmbedThumbnail{URL: "attachment://hero.png"}
	}

	_, _ = s.ChannelMessageSendComplex(m.ChannelID, &discordgo.MessageSend{
		Embeds: []*discordgo.MessageEmbed{embed},
		Files:  files,
	})
	return true
}

// =====================================================================
// Pure-Go Hero Quiz Image Generator + EN/RU Guess Matching
// =====================================================================

// RenderHeroQuizImage transforms an official hero portrait into a 280x280 PNG
// challenge image according to mode (zoomed crop, pixel mosaic, or silhouette).
func RenderHeroQuizImage(src image.Image, mode quizMode) ([]byte, error) {
	const size = 280
	dst := image.NewRGBA(image.Rect(0, 0, size, size))
	fillBackground(dst, cBgDark, color.RGBA{192, 132, 252, 255})

	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	if sw <= 0 || sh <= 0 {
		return nil, fmt.Errorf("empty source portrait")
	}

	switch mode {
	case quizModeZoom:
		// Pick an interesting 45% square crop from the central 75% of the portrait.
		cropSize := int(float64(minInt(sw, sh)) * 0.46)
		if cropSize < 16 {
			cropSize = minInt(sw, sh)
		}
		maxOffX := maxInt(1, sw-cropSize)
		maxOffY := maxInt(1, sh-cropSize)
		ox := sw/8 + cryptoRandInt(maxInt(1, maxOffX-sw/4))
		oy := sh/8 + cryptoRandInt(maxInt(1, maxOffY-sh/4))
		if ox+cropSize > sw {
			ox = sw - cropSize
		}
		if oy+cropSize > sh {
			oy = sh - cropSize
		}
		for y := 20; y < size-20; y++ {
			for x := 20; x < size-20; x++ {
				u := float64(ox) + float64(x-20)/float64(size-40)*float64(cropSize)
				v := float64(oy) + float64(y-20)/float64(size-40)*float64(cropSize)
				c := sampleBilinear(src, sb, u, v)
				if c.A > 20 {
					dst.SetRGBA(x, y, blendColor(dst.RGBAAt(x, y), color.RGBA{c.R, c.G, c.B, 255}, float64(c.A)/255.0))
				}
			}
		}
		strokeRoundedRect(dst, 20, 20, size-40, size-40, 12, color.RGBA{192, 132, 252, 255})

	case quizModePixel:
		// 12x12 chunky pixel mosaic inside a circular frame.
		const blocks = 12
		cx, cy, r := size/2, size/2, 112
		r2 := r * r
		for by := 0; by < blocks; by++ {
			for bx := 0; bx < blocks; bx++ {
				su := (float64(bx) + 0.5) / blocks * float64(sw)
				sv := (float64(by) + 0.5) / blocks * float64(sh)
				c := sampleBilinear(src, sb, su, sv)
				x1 := 28 + bx*(size-56)/blocks
				x2 := 28 + (bx+1)*(size-56)/blocks
				y1 := 28 + by*(size-56)/blocks
				y2 := 28 + (by+1)*(size-56)/blocks
				for py := y1; py < y2; py++ {
					for px := x1; px < x2; px++ {
						if (px-cx)*(px-cx)+(py-cy)*(py-cy) <= r2 && c.A > 20 {
							dst.SetRGBA(px, py, color.RGBA{c.R, c.G, c.B, 255})
						}
					}
				}
			}
		}

	default: // quizModeSilhouette: high-contrast neon edge/shadow render
		cx, cy, r := size/2, size/2, 114
		r2 := r * r
		neon := color.RGBA{56, 189, 248, 255}
		for py := 24; py < size-24; py++ {
			for px := 24; px < size-24; px++ {
				if (px-cx)*(px-cx)+(py-cy)*(py-cy) > r2 {
					continue
				}
				u := float64(px-24) / float64(size-48) * float64(sw)
				v := float64(py-24) / float64(size-48) * float64(sh)
				c := sampleBilinear(src, sb, u, v)
				if c.A < 30 {
					continue
				}
				// Quantized dark duotone: keeps iconic hair/mask/eyes silhouette recognizable!
				luma := (0.299*float64(c.R) + 0.587*float64(c.G) + 0.114*float64(c.B)) / 255.0
				intensity := 0.08
				if luma > 0.62 {
					intensity = 0.85
				} else if luma > 0.38 {
					intensity = 0.35
				}
				dst.SetRGBA(px, py, blendColor(cBgDark, neon, intensity))
			}
		}
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, dst); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func encodeFullHeroPortrait(heroName string) []byte {
	img := LoadHeroPortrait(heroName)
	if img == nil {
		return nil
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil
	}
	return buf.Bytes()
}

var ruHeroAliases = map[string]string{
	"фанни": "fanny", "фэнни": "fanny",
	"хаябуса": "hayabusa", "харик": "harith", "харит": "harith",
	"линг": "ling", "линь": "ling",
	"гусь": "gusion", "гусион": "gusion",
	"чоу": "chou", "чу": "chou",
	"тигрил": "tigreal", "тигриал": "tigreal",
	"лейла": "layla", "мия": "miya", "эстес": "estes",
	"ангела": "angela", "франко": "franco", "кагура": "kagura",
	"нана": "nana", "сабер": "saber", "алукард": "alucard",
	"гренжер": "granger", "грейнджер": "granger",
	"броуди": "brody", "беатрис": "beatrix", "кэрри": "karrie",
	"москов": "moskov", "клауд": "claude", "ванван": "wanwan",
	"мелисса": "melissa", "иксия": "ixia", "арлотт": "arlott",
	"джой": "joy", "джулиан": "julian", "нолан": "nolan",
	"суйо": "suyou", "лукас": "lukas", "калея": "kalea",
	"фредринн": "fredrinn", "фредрин": "fredrinn",
	"ючжун": "yuzhong", "южонг": "yuzhong",
	"лапу": "lapulapu", "лапулапу": "lapulapu",
	"пакито": "paquito", "чип": "chip", "матильда": "mathilda",
	"флорин": "floryn", "дигги": "diggie", "кхуфра": "khufra",
	"атлас": "atlas", "минситтар": "minsitthar", "валентина": "valentina",
	"фаша": "pharsa", "новерия": "novaria", "ксавьер": "xavier",
	"сесилион": "cecilion", "вексана": "vexana", "люнокс": "lunox",
	"лои": "luoyi", "лилия": "lylia", "селена": "selena",
	"горд": "gord", "аврора": "aurora", "валир": "valir",
	"вейл": "vale", "чжусинь": "zhuxin", "циклоп": "cyclops",
	"ланселот": "lancelot", "ланс": "lancelot", "хелкарт": "helcurt",
	"ханзо": "hanzo", "наталия": "natalia", "амон": "aamon",
	"карина": "karina", "инь": "yin", "дирот": "dyrroth",
	"теризла": "terizla", "тамуз": "thamuz", "эсмеральда": "esmeralda",
	"уранус": "uranus", "баданг": "badang", "мартис": "martis",
	"альфа": "alpha", "аргус": "argus", "фрея": "freya",
	"бальмонд": "balmond", "зилонг": "zilong", "сан": "sun",
	"руби": "ruby", "хильда": "hilda", "аулус": "aulus",
	"маша": "masha", "сильвана": "silvanna", "фовеус": "phoveus",
	"чичи": "cici", "бенедетта": "benedetta", "халид": "khaleed",
	"леоморд": "leomord", "иксборг": "xborg", "эксборг": "xborg",
	"гвиневра": "guinevere", "джаухед": "jawhead", "грок": "grock",
	"джонсон": "johnson", "акай": "akai", "лолита": "lolita",
	"минотавр": "minotaur", "гатоткача": "gatotkaca", "хилос": "hylos",
	"белерик": "belerick", "баксия": "baxia", "баратс": "barats",
	"глу": "gloo", "эдит": "edith", "кармилла": "carmilla",
	"рафаэла": "rafaela", "фарамис": "faramis", "лесли": "lesley",
	"бруно": "bruno", "клинт": "clint", "иритель": "irithel",
	"кимми": "kimmy", "пополь": "popolandkupa", "натан": "natan",
	"ханаби": "hanabi", "роджер": "roger", "харли": "harley",
	"одетта": "odette", "кадита": "kadita", "ив": "yve",
	"заск": "zhask", "алиса": "alice", "эйдора": "eudora",
	"чанэ": "change", "исуньшин": "yisunshin", "исунсин": "yisunshin",
	"сора": "sora", "марсель": "marcel", "хирара": "hirara",
	"зетиан": "zetian", "обсидия": "obsidia",
}

func matchesHeroGuess(guess, targetHero string) bool {
	targetKey := normalizeHeroKey(targetHero)
	if targetKey == "" {
		return false
	}
	if normalizeHeroKey(guess) == targetKey {
		return true
	}

	// Check Cyrillic alias table (stripped of spaces/punctuation).
	var cyr strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(guess)) {
		if (r >= 'а' && r <= 'я') || r == 'ё' {
			if r == 'ё' {
				r = 'е'
			}
			cyr.WriteRune(r)
		}
	}
	if alias, ok := ruHeroAliases[cyr.String()]; ok && alias == targetKey {
		return true
	}

	// Generic Cyrillic -> Latin transliteration fallback.
	if cyr.Len() > 0 && normalizeHeroKey(translitRuToLat(cyr.String())) == targetKey {
		return true
	}
	return false
}

func translitRuToLat(s string) string {
	table := map[rune]string{
		'а': "a", 'б': "b", 'в': "v", 'г': "g", 'д': "d", 'е': "e",
		'ж': "zh", 'з': "z", 'и': "i", 'й': "y", 'к': "k", 'л': "l",
		'м': "m", 'н': "n", 'о': "o", 'п': "p", 'р': "r", 'с': "s",
		'т': "t", 'у': "u", 'ф': "f", 'х': "h", 'ц': "c", 'ч': "ch",
		'ш': "sh", 'щ': "sh", 'ы': "y", 'э': "e", 'ю': "yu", 'я': "ya",
	}
	var sb strings.Builder
	for _, r := range s {
		if rep, ok := table[r]; ok {
			sb.WriteString(rep)
		}
	}
	return sb.String()
}

func cryptoRandInt(max int) int {
	if max <= 1 {
		return 0
	}
	n, err := rand.Int(rand.Reader, big.NewInt(int64(max)))
	if err != nil {
		return int(time.Now().UnixNano() % int64(max))
	}
	return int(n.Int64())
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
