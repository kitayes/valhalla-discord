"""
Hero portrait recognizer for MLBB scoreboards.

Loads all 133 official circular hero portraits from assets/heroes/ (via
heroes.json manifest or directory scan) and matches circular crops extracted
from post-match scoreboards using a fast, deterministic multi-feature score:
  - 0.45 * circular-masked normalized cross-correlation (BGR)
  - 0.25 * circular-masked Sobel edge correlation
  - 0.30 * circular-masked HSV color histogram correlation
"""

from __future__ import annotations

import json
import os
from dataclasses import dataclass
from pathlib import Path
from typing import List, Optional, Tuple

import cv2
import numpy as np

TEMPLATE_SIZE = 64


@dataclass
class HeroTemplate:
    name: str
    bgr: np.ndarray        # 64x64 float32 zero-mean unit-norm inside circle mask
    edges: np.ndarray      # 64x64 float32 Sobel magnitude zero-mean unit-norm
    hist: np.ndarray       # normalized HSV histogram inside circle mask


def _circle_mask(size: int = TEMPLATE_SIZE, radius_ratio: float = 0.44) -> np.ndarray:
    yy, xx = np.ogrid[:size, :size]
    center = (size - 1) / 2.0
    r = size * radius_ratio
    return ((xx - center) ** 2 + (yy - center) ** 2) <= (r * r)


CIRCLE_MASK = _circle_mask(TEMPLATE_SIZE, 0.43)
CIRCLE_MASK_U8 = (CIRCLE_MASK.astype(np.uint8) * 255)


def _norm_vec(arr: np.ndarray, mask: np.ndarray) -> np.ndarray:
    vals = arr[mask].astype(np.float32)
    vals -= vals.mean()
    norm = float(np.linalg.norm(vals))
    if norm < 1e-6:
        return np.zeros_like(vals)
    return vals / norm


def _extract_features(bgr_img: np.ndarray) -> Tuple[np.ndarray, np.ndarray, np.ndarray]:
    resized = cv2.resize(bgr_img, (TEMPLATE_SIZE, TEMPLATE_SIZE), interpolation=cv2.INTER_AREA)

    # Color vector inside inner circle (ignores outer frame/border rings).
    bgr_vec = _norm_vec(resized, CIRCLE_MASK)

    # Edge magnitude vector (robust to minor brightness/gamma differences).
    gray = cv2.cvtColor(resized, cv2.COLOR_BGR2GRAY)
    gx = cv2.Sobel(gray, cv2.CV_32F, 1, 0, ksize=3)
    gy = cv2.Sobel(gray, cv2.CV_32F, 0, 1, ksize=3)
    mag = cv2.magnitude(gx, gy)
    edge_vec = _norm_vec(mag, CIRCLE_MASK)

    # HSV histogram (hue + saturation) inside inner circle.
    hsv = cv2.cvtColor(resized, cv2.COLOR_BGR2HSV)
    hist = cv2.calcHist([hsv], [0, 1], CIRCLE_MASK_U8, [24, 16], [0, 180, 0, 256])
    cv2.normalize(hist, hist)
    hist = hist.flatten().astype(np.float32)

    return bgr_vec, edge_vec, hist


class HeroMatcher:
    def __init__(self, heroes_dir: str | Path) -> None:
        self.heroes_dir = Path(heroes_dir)
        self.templates: List[HeroTemplate] = []
        self._load_all()

    def _load_all(self) -> None:
        if not self.heroes_dir.exists():
            return

        manifest = self.heroes_dir / "heroes.json"
        entries: List[Tuple[str, Path]] = []

        if manifest.exists():
            try:
                data = json.loads(manifest.read_text(encoding="utf-8"))
                for item in data:
                    name = str(item.get("name", "")).strip()
                    fname = str(item.get("file", "")).strip()
                    if name and fname:
                        p = self.heroes_dir / fname
                        if p.exists():
                            entries.append((name, p))
            except Exception:
                entries = []

        if not entries:
            for p in sorted(self.heroes_dir.iterdir()):
                if p.suffix.lower() in {".png", ".webp", ".jpg", ".jpeg"}:
                    entries.append((p.stem, p))

        for name, path in entries:
            img = cv2.imread(str(path), cv2.IMREAD_UNCHANGED)
            if img is None:
                continue
            if img.ndim == 3 and img.shape[2] == 4:
                # Composite RGBA portrait over neutral dark scoreboard background.
                alpha = img[:, :, 3:4].astype(np.float32) / 255.0
                bg = np.full_like(img[:, :, :3], 24, dtype=np.float32)
                bgr = (img[:, :, :3].astype(np.float32) * alpha + bg * (1.0 - alpha)).astype(np.uint8)
            else:
                bgr = img if img.ndim == 3 else cv2.cvtColor(img, cv2.COLOR_GRAY2BGR)

            bgr_vec, edge_vec, hist = _extract_features(bgr)
            self.templates.append(HeroTemplate(name=name, bgr=bgr_vec, edges=edge_vec, hist=hist))

    @property
    def count(self) -> int:
        return len(self.templates)

    def match_crop(self, crop_bgr: np.ndarray, min_score: float = 0.25) -> Tuple[str, float]:
        """Returns (best_hero_name, confidence in [0, 1])."""
        if not self.templates or crop_bgr is None or crop_bgr.size == 0:
            return "", 0.0

        h, w = crop_bgr.shape[:2]
        if h < 14 or w < 14:
            return "", 0.0

        # Ensure square centered crop around the hero portrait.
        side = min(h, w)
        y0 = (h - side) // 2
        x0 = (w - side) // 2
        square = crop_bgr[y0 : y0 + side, x0 : x0 + side]

        bgr_vec, edge_vec, hist = _extract_features(square)

        best_name = ""
        best_score = -1.0
        for tpl in self.templates:
            c_bgr = float(np.dot(bgr_vec, tpl.bgr))
            c_edge = float(np.dot(edge_vec, tpl.edges))
            c_hist = float(cv2.compareHist(hist, tpl.hist, cv2.HISTCMP_CORREL))
            score = 0.45 * c_bgr + 0.25 * c_edge + 0.30 * c_hist
            if score > best_score:
                best_score = score
                best_name = tpl.name

        conf = max(0.0, min(1.0, best_score))
        if conf < min_score:
            return "", conf
        return best_name, conf


def locate_and_match_hero(row_bgr: np.ndarray, side: int, matcher: HeroMatcher) -> Tuple[str, float]:
    """
    Finds the circular hero portrait inside one player row strip and matches it
    against all 133 hero templates.

    In MLBB's 2-column scoreboard:
      - side 0 (left team): portrait sits near the left end of the row (x in ~0..22%)
      - side 1 (right team): portrait sits near the right end (or left in mirrored layouts)
    We test the primary candidate circle + HoughCircle refinement and pick the
    highest-confidence match.
    """
    if row_bgr is None or row_bgr.size == 0 or matcher.count == 0:
        return "", 0.0

    rh, rw = row_bgr.shape[:2]
    if rh < 16 or rw < 40:
        return "", 0.0

    # Candidate square regions (portrait diameter is ~75-90% of row height).
    diam = int(min(rh * 0.88, rw * 0.22))
    if diam < 16:
        return "", 0.0

    cy = rh // 2
    candidates: List[np.ndarray] = []

    if side == 0:
        x_centers = [int(rw * 0.08), int(rw * 0.13), int(rw * 0.18)]
    else:
        x_centers = [int(rw * 0.92), int(rw * 0.87), int(rw * 0.08)]

    for cx in x_centers:
        x1 = max(0, cx - diam // 2)
        y1 = max(0, cy - diam // 2)
        x2 = min(rw, x1 + diam)
        y2 = min(rh, y1 + diam)
        if x2 - x1 >= 16 and y2 - y1 >= 16:
            candidates.append(row_bgr[y1:y2, x1:x2])

    # Also try HoughCircles on the outer 28% band of the row for exact lock-on.
    band = row_bgr[:, : int(rw * 0.28)] if side == 0 else row_bgr[:, int(rw * 0.72) :]
    if band.size > 0:
        gray = cv2.GaussianBlur(cv2.cvtColor(band, cv2.COLOR_BGR2GRAY), (5, 5), 1.2)
        min_r = max(8, int(rh * 0.26))
        max_r = max(min_r + 2, int(rh * 0.48))
        circles = cv2.HoughCircles(
            gray,
            cv2.HOUGH_GRADIENT,
            dp=1.2,
            minDist=max(12, rh // 2),
            param1=80,
            param2=22,
            minRadius=min_r,
            maxRadius=max_r,
        )
        if circles is not None:
            for c in circles[0][:2]:
                cx, cy_c, r = int(c[0]), int(c[1]), int(c[2])
                x1, y1 = max(0, cx - r), max(0, cy_c - r)
                x2, y2 = min(band.shape[1], cx + r), min(band.shape[0], cy_c + r)
                if x2 - x1 >= 16 and y2 - y1 >= 16:
                    candidates.append(band[y1:y2, x1:x2])

    best_name, best_conf = "", 0.0
    for crop in candidates:
        name, conf = matcher.match_crop(crop)
        if conf > best_conf:
            best_name, best_conf = name, conf

    return best_name, best_conf
