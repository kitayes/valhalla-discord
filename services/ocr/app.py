"""
FastAPI HTTP server exposing the local MLBB OpenCV + RapidOCR + 133-hero parser.
"""

from __future__ import annotations

import json
import os
from typing import List, Optional

from fastapi import FastAPI, File, Form, HTTPException, UploadFile

from parser import ScoreboardParser

HEROES_DIR = os.environ.get("HEROES_DIR", "/app/assets/heroes")

app = FastAPI(title="Valhalla MLBB OCR Service", version="1.0.0")
scoreboard_parser = ScoreboardParser(HEROES_DIR)


@app.get("/health")
def health() -> dict:
    return {
        "status": "ok",
        "heroes_loaded": scoreboard_parser.hero_matcher.count,
    }


@app.post("/parse")
async def parse_scoreboard(
    image: UploadFile = File(...),
    expected_players: Optional[str] = Form(default=None),
) -> dict:
    raw = await image.read()
    if not raw:
        raise HTTPException(status_code=400, detail="empty image")

    expected: List[str] = []
    if expected_players:
        try:
            parsed_list = json.loads(expected_players)
            if isinstance(parsed_list, list):
                expected = [str(x) for x in parsed_list if str(x).strip()]
        except json.JSONDecodeError as exc:
            raise HTTPException(status_code=400, detail=f"invalid expected_players json: {exc}") from exc

    try:
        outcome = scoreboard_parser.parse(raw, expected_players=expected or None)
    except ValueError as exc:
        raise HTTPException(status_code=422, detail=str(exc)) from exc

    return {
        "players": [
            {
                "player_name": p.player_name,
                "result": p.result,
                "kills": p.kills,
                "deaths": p.deaths,
                "assists": p.assists,
                "champion": p.champion,
                "hero_confidence": p.hero_confidence,
            }
            for p in outcome.players
        ],
        "mvp": outcome.mvp,
        "svp": outcome.svp,
        "confidence": outcome.confidence,
        "phash": outcome.phash,
        "warnings": outcome.warnings,
    }
