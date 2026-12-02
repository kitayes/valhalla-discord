"""
OpenCV + RapidOCR (PaddleOCR PP-OCRv4 ONNX) scoreboard parser for MLBB 5v5 matches.

Pipeline:
  1. Compute 64-bit perceptual hash (pHash) for screenshot anti-fraud.
  2. Run RapidOCR on the full scoreboard image (single pass -> fast!).
  3. Detect Victory / Defeat banner (EN & RU + top-header color cue).
  4. Partition the 5v5 scoreboard into 2 sides x 5 player rows dynamically
     relative to detected text bands (works across 16:9, 19.5:9, 20:9, iPad).
  5. Per row: extract K/D/A, numeric rating, MVP/SVP badge, raw nickname,
     and match the circular hero portrait against all 133 heroes in assets/heroes/.
  6. If expected_players (the 10 mix players) are provided, solve optimal 1-to-1
     matching via the Hungarian algorithm so messy Unicode nicks map cleanly.
  7. Run math sanity checks (5 WIN / 5 LOSE, kills ~= opposing deaths) and emit
     a calibrated overall confidence score.
"""

from __future__ import annotations

import re
from dataclasses import dataclass, field
from difflib import SequenceMatcher
from typing import Dict, List, Optional, Tuple

import cv2
import numpy as np
from rapidocr_onnxruntime import RapidOCR
from scipy.optimize import linear_sum_assignment

from hero_matcher import HeroMatcher, locate_and_match_hero

KDA_SLASH_RE = re.compile(r"(?<!\d)(\d{1,2})\s*[/|\\]\s*(\d{1,2})\s*[/|\\]\s*(\d{1,2})(?!\d)")
RATING_RE = re.compile(r"^\d{1,2}\.\d$")
PURE_INT_RE = re.compile(r"^\d{1,2}$")
GOLD_RE = re.compile(r"^\d{4,5}$")

VICTORY_KEYWORDS = ("victory", "победа", "win", "виктория")
DEFEAT_KEYWORDS = ("defeat", "поражение", "lose", "defeated")
UI_NOISE_WORDS = {
    "victory", "defeat", "победа", "поражение", "mvp", "svp", "svpg",
    "data", "battle data", "данные", "боя", "gold", "золото", "kda",
    "continue", "продолжить", "share", "поделиться", "save", "replay",
    "report", "like", "follow", "add", "lv", "lvl",
}


@dataclass
class OCRBox:
    text: str
    score: float
    cx: float
    cy: float
    x1: float
    y1: float
    x2: float
    y2: float


@dataclass
class ParsedPlayer:
    player_name: str
    result: str
    kills: int
    deaths: int
    assists: int
    champion: str
    hero_confidence: float = 0.0
    rating: float = 0.0
    is_mvp_badge: bool = False
    is_svp_badge: bool = False


@dataclass
class ParseOutcome:
    players: List[ParsedPlayer] = field(default_factory=list)
    mvp: str = ""
    svp: str = ""
    confidence: float = 0.0
    phash: str = ""
    warnings: List[str] = field(default_factory=list)


def compute_phash(bgr: np.ndarray) -> str:
    """64-bit DCT perceptual hash (catches re-compressed/re-saved duplicates)."""
    gray = cv2.cvtColor(bgr, cv2.COLOR_BGR2GRAY)
    small = cv2.resize(gray, (32, 32), interpolation=cv2.INTER_AREA).astype(np.float32)
    dct = cv2.dct(small)[:8, :8]
    med = float(np.median(dct[1:]))  # skip DC component
    bits = (dct > med).flatten()
    val = 0
    for b in bits:
        val = (val << 1) | int(bool(b))
    return f"{val:016x}"


def _normalize_nick(s: str) -> str:
    return re.sub(r"[^a-zA-Zа-яА-ЯёЁ0-9._-]+", "", s.lower().strip())


def _nick_similarity(a: str, b: str) -> float:
    na, nb = _normalize_nick(a), _normalize_nick(b)
    if not na or not nb:
        return 0.0
    if na == nb:
        return 1.0
    return SequenceMatcher(None, na, nb).ratio()


class ScoreboardParser:
    def __init__(self, heroes_dir: str) -> None:
        self.ocr = RapidOCR()
        self.hero_matcher = HeroMatcher(heroes_dir)

    def parse(self, image_bytes: bytes, expected_players: Optional[List[str]] = None) -> ParseOutcome:
        arr = np.frombuffer(image_bytes, dtype=np.uint8)
        bgr = cv2.imdecode(arr, cv2.IMREAD_COLOR)
        if bgr is None:
            raise ValueError("cannot decode image bytes")

        h, w = bgr.shape[:2]
        phash = compute_phash(bgr)

        # Upscale small/compressed screenshots so small KDA digits read cleanly.
        work = bgr
        scale = 1.0
        if w < 1400:
            scale = 1600.0 / float(w)
            work = cv2.resize(bgr, (int(w * scale), int(h * scale)), interpolation=cv2.INTER_CUBIC)
        wh, ww = work.shape[:2]

        raw_res, _ = self.ocr(work)
        boxes: List[OCRBox] = []
        if raw_res:
            for item in raw_res:
                pts, text, conf = item[0], str(item[1]).strip(), float(item[2])
                if not text:
                    continue
                xs = [p[0] for p in pts]
                ys = [p[1] for p in pts]
                x1, x2 = min(xs), max(xs)
                y1, y2 = min(ys), max(ys)
                boxes.append(
                    OCRBox(
                        text=text,
                        score=conf,
                        cx=(x1 + x2) / 2.0,
                        cy=(y1 + y2) / 2.0,
                        x1=x1,
                        y1=y1,
                        x2=x2,
                        y2=y2,
                    )
                )

        warnings: List[str] = []
        left_won = self._detect_left_won(work, boxes, warnings)

        # Locate vertical bounds of the 5-row scoreboard grid.
        y_top, y_bot = self._detect_table_y_bounds(wh, ww, boxes)
        row_h = (y_bot - y_top) / 5.0
        mid_x = ww / 2.0

        # Bucket OCR boxes into (side, row_idx).
        grid: Dict[Tuple[int, int], List[OCRBox]] = {(s, r): [] for s in (0, 1) for r in range(5)}
        for b in boxes:
            if b.cy < y_top - row_h * 0.25 or b.cy > y_bot + row_h * 0.25:
                continue
            side = 0 if b.cx < mid_x else 1
            r_idx = int((b.cy - y_top) / max(1.0, row_h))
            r_idx = max(0, min(4, r_idx))
            grid[(side, r_idx)].append(b)

        parsed_players: List[ParsedPlayer] = []
        kda_found = 0
        hero_found = 0

        for side in (0, 1):
            side_won = left_won if side == 0 else (not left_won)
            res_str = "WIN" if side_won else "LOSE"

            for r_idx in range(5):
                ry1 = max(0, int(y_top + r_idx * row_h))
                ry2 = min(wh, int(y_top + (r_idx + 1) * row_h))
                rx1 = 0 if side == 0 else int(mid_x)
                rx2 = int(mid_x) if side == 0 else ww
                row_crop = work[ry1:ry2, rx1:rx2]

                hero_name, hero_conf = locate_and_match_hero(row_crop, side, self.hero_matcher)
                if hero_name:
                    hero_found += 1

                row_boxes = sorted(grid[(side, r_idx)], key=lambda bx: bx.x1)
                k, d, a, has_kda = self._extract_kda(row_boxes)
                if has_kda:
                    kda_found += 1

                rating, is_mvp, is_svp = self._extract_rating_and_medals(row_boxes)
                raw_name = self._extract_name(row_boxes)
                if not raw_name:
                    raw_name = f"Player_{side+1}_{r_idx+1}"

                parsed_players.append(
                    ParsedPlayer(
                        player_name=raw_name,
                        result=res_str,
                        kills=k,
                        deaths=d,
                        assists=a,
                        champion=hero_name,
                        hero_confidence=round(hero_conf, 3),
                        rating=rating,
                        is_mvp_badge=is_mvp,
                        is_svp_badge=is_svp,
                    )
                )

        # Optimal 1-to-1 matching against expected mix player roster.
        match_quality = 1.0
        if expected_players:
            match_quality = self._assign_expected_names(parsed_players, expected_players)

        # Determine MVP (winning side) & SVP (losing side).
        mvp_name = self._pick_medal(parsed_players, winning_side=True)
        svp_name = self._pick_medal(parsed_players, winning_side=False)

        # Sanity checks: kills on side A ~= deaths on side B.
        kills_l = sum(p.kills for p in parsed_players[:5])
        deaths_l = sum(p.deaths for p in parsed_players[:5])
        kills_r = sum(p.kills for p in parsed_players[5:])
        deaths_r = sum(p.deaths for p in parsed_players[5:])
        math_ok = abs(kills_l - deaths_r) <= 3 and abs(kills_r - deaths_l) <= 3 and (kills_l + kills_r) > 0
        if not math_ok:
            warnings.append(f"kda_mismatch: L({kills_l}K/{deaths_l}D) vs R({kills_r}K/{deaths_r}D)")

        # Calibrated confidence score in [0, 1].
        kda_ratio = kda_found / 10.0
        hero_ratio = hero_found / 10.0
        math_bonus = 0.20 if math_ok else 0.0
        confidence = round(
            0.40 * kda_ratio + 0.25 * match_quality + 0.15 * hero_ratio + math_bonus,
            3,
        )

        return ParseOutcome(
            players=parsed_players,
            mvp=mvp_name,
            svp=svp_name,
            confidence=confidence,
            phash=phash,
            warnings=warnings,
        )

    def _detect_left_won(self, img: np.ndarray, boxes: List[OCRBox], warnings: List[str]) -> bool:
        wh, ww = img.shape[:2]
        for b in boxes:
            if b.cy > wh * 0.28:
                continue
            low = b.text.lower()
            if any(k in low for k in VICTORY_KEYWORDS):
                return b.cx < ww * 0.65
            if any(k in low for k in DEFEAT_KEYWORDS):
                return not (b.cx < ww * 0.65)

        # Fallback: top banner gold/blue (victory) vs red (defeat) hue ratio.
        banner = img[: int(wh * 0.20), int(ww * 0.25) : int(ww * 0.75)]
        if banner.size > 0:
            hsv = cv2.cvtColor(banner, cv2.COLOR_BGR2HSV)
            gold_blue = np.count_nonzero(((hsv[:, :, 0] >= 15) & (hsv[:, :, 0] <= 35)) | ((hsv[:, :, 0] >= 95) & (hsv[:, :, 0] <= 130)))
            red = np.count_nonzero((hsv[:, :, 0] <= 10) | (hsv[:, :, 0] >= 170))
            return gold_blue >= red

        warnings.append("winner_banner_uncertain")
        return True

    def _detect_table_y_bounds(self, wh: int, ww: int, boxes: List[OCRBox]) -> Tuple[float, float]:
        """Infers scoreboard vertical span from KDA/rating text boxes; falls back to MLBB defaults."""
        kda_ys: List[float] = []
        for b in boxes:
            if b.cy < wh * 0.16 or b.cy > wh * 0.94:
                continue
            if KDA_SLASH_RE.search(b.text) or RATING_RE.match(b.text):
                kda_ys.append(b.cy)

        if len(kda_ys) >= 4:
            lo, hi = min(kda_ys), max(kda_ys)
            span = hi - lo
            if span > wh * 0.25:
                step = span / 4.0
                return max(wh * 0.15, lo - step * 0.5), min(wh * 0.95, hi + step * 0.5)

        return wh * 0.23, wh * 0.87

    def _extract_kda(self, row_boxes: List[OCRBox]) -> Tuple[int, int, int, bool]:
        # 1. Explicit "K/D/A" token in a single OCR box.
        for b in row_boxes:
            m = KDA_SLASH_RE.search(b.text)
            if m:
                return int(m.group(1)), int(m.group(2)), int(m.group(3)), True

        # 2. Joined text across adjacent small boxes in the row.
        joined = " ".join(b.text for b in row_boxes)
        m = KDA_SLASH_RE.search(joined)
        if m:
            return int(m.group(1)), int(m.group(2)), int(m.group(3)), True

        # 3. Three consecutive small integer tokens (when slashes are faint).
        small_ints = [int(b.text) for b in row_boxes if PURE_INT_RE.match(b.text) and int(b.text) <= 40]
        if len(small_ints) >= 3:
            # Skip leading hero level (typically 12..15) if 4+ ints exist.
            if len(small_ints) >= 4 and 1 <= small_ints[0] <= 15:
                return small_ints[1], small_ints[2], small_ints[3], True
            return small_ints[0], small_ints[1], small_ints[2], True

        return 0, 0, 0, False

    def _extract_rating_and_medals(self, row_boxes: List[OCRBox]) -> Tuple[float, bool, bool]:
        rating = 0.0
        is_mvp = False
        is_svp = False
        for b in row_boxes:
            low = b.text.lower().strip()
            if "mvp" in low:
                is_mvp = True
            if "svp" in low:
                is_svp = True
            if RATING_RE.match(low):
                try:
                    val = float(low)
                    if 2.0 <= val <= 16.5:
                        rating = val
                except ValueError:
                    pass
        return rating, is_mvp, is_svp

    def _extract_name(self, row_boxes: List[OCRBox]) -> str:
        candidates: List[str] = []
        for b in row_boxes:
            txt = b.text.strip()
            low = txt.lower()
            if not txt or low in UI_NOISE_WORDS:
                continue
            if KDA_SLASH_RE.search(txt) or RATING_RE.match(txt) or PURE_INT_RE.match(txt) or GOLD_RE.match(txt):
                continue
            # Ignore pure punctuation / 1-char OCR artifacts.
            if len(re.sub(r"[^a-zA-Zа-яА-ЯёЁ0-9]", "", txt)) < 2:
                continue
            candidates.append(txt)

        if not candidates:
            return ""
        # Pick the longest meaningful text fragment in the row as the nickname.
        return max(candidates, key=len)

    def _assign_expected_names(self, players: List[ParsedPlayer], expected: List[str]) -> float:
        clean_expected = [e.strip() for e in expected if e and e.strip()]
        if not clean_expected:
            return 1.0

        n_rows = len(players)
        n_exp = len(clean_expected)
        cost = np.ones((n_rows, n_exp), dtype=np.float32)

        for i, p in enumerate(players):
            for j, exp_name in enumerate(clean_expected):
                sim = _nick_similarity(p.player_name, exp_name)
                cost[i, j] = 1.0 - sim

        row_ind, col_ind = linear_sum_assignment(cost)
        sims: List[float] = []
        for r, c in zip(row_ind, col_ind):
            sim = 1.0 - float(cost[r, c])
            sims.append(sim)
            if sim >= 0.35:
                players[r].player_name = clean_expected[c]

        return sum(sims) / max(1, len(sims))

    def _pick_medal(self, players: List[ParsedPlayer], winning_side: bool) -> str:
        want = "WIN" if winning_side else "LOSE"
        side_players = [p for p in players if p.result == want]
        if not side_players:
            return ""
        for p in side_players:
            if winning_side and p.is_mvp_badge:
                return p.player_name
            if not winning_side and p.is_svp_badge:
                return p.player_name
        best = max(side_players, key=lambda p: (p.rating, p.kills * 2 + p.assists - p.deaths))
        if best.rating > 0 or (best.kills + best.assists) > 0:
            return best.player_name
        return ""
