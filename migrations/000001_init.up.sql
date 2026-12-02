-- Valhalla Discord Bot — unified initial schema.

CREATE EXTENSION IF NOT EXISTS vector;

-- =====================================================================
-- Settings, server licenses, and queue moderation
-- =====================================================================

CREATE TABLE bot_settings (
    key   VARCHAR(50) PRIMARY KEY,
    value TEXT
);

INSERT INTO bot_settings (key, value)
VALUES ('season_start_date', '2000-01-01T00:00:00Z')
ON CONFLICT DO NOTHING;

CREATE TABLE player_resets (
    player_name VARCHAR(255) PRIMARY KEY,
    reset_date  TIMESTAMPTZ NOT NULL
);

CREATE TABLE discord_servers (
    id                 SERIAL PRIMARY KEY,
    guild_id           VARCHAR(64) NOT NULL UNIQUE,
    license_status     VARCHAR(16) NOT NULL DEFAULT 'TRIAL'
        CHECK (license_status IN ('TRIAL', 'PRO', 'EXPIRED')),
    license_expires_at TIMESTAMPTZ NOT NULL DEFAULT (NOW() + INTERVAL '30 days'),
    created_at         TIMESTAMPTZ DEFAULT NOW()
);

CREATE TABLE queue_bans (
    id           SERIAL PRIMARY KEY,
    discord_id   VARCHAR(64) NOT NULL UNIQUE,
    reason       VARCHAR(255) DEFAULT '',
    banned_until TIMESTAMPTZ NOT NULL,
    created_at   TIMESTAMPTZ DEFAULT NOW()
);

CREATE INDEX idx_queue_bans_banned_until ON queue_bans(banned_until);

-- =====================================================================
-- Players, aliases, and nickname history
-- =====================================================================

CREATE TABLE players (
    id                  SERIAL PRIMARY KEY,
    name                VARCHAR(255) NOT NULL UNIQUE,
    created_at          TIMESTAMPTZ DEFAULT NOW(),
    is_deleted          BOOLEAN DEFAULT FALSE,
    deleted_at          TIMESTAMPTZ,
    discord_id          VARCHAR(64),
    name_embedding      vector(768),
    current_mmr         INT DEFAULT 1000,
    points              INT NOT NULL DEFAULT 100,
    mvp_count           INT DEFAULT 0,
    svp_count           INT DEFAULT 0,
    xp                  BIGINT NOT NULL DEFAULT 0,
    level               INT NOT NULL DEFAULT 1,
    voice_seconds       BIGINT NOT NULL DEFAULT 0,
    messages_count      BIGINT NOT NULL DEFAULT 0,
    last_daily_at       TIMESTAMPTZ,
    daily_streak        INT NOT NULL DEFAULT 0,
    profile_title       VARCHAR(64) NOT NULL DEFAULT '',
    profile_color       INT NOT NULL DEFAULT 0,
    bet_insurance_count INT NOT NULL DEFAULT 0,
    raffle_tickets      INT NOT NULL DEFAULT 0,
    favorite_heroes     TEXT[] NOT NULL DEFAULT '{}'
);

CREATE INDEX idx_players_is_deleted ON players(is_deleted);
CREATE INDEX idx_players_name_embedding ON players USING hnsw (name_embedding vector_cosine_ops);
CREATE UNIQUE INDEX idx_players_discord_id_unique ON players(discord_id) WHERE discord_id IS NOT NULL;
CREATE INDEX idx_players_points ON players(points DESC) WHERE is_deleted = FALSE;
CREATE INDEX idx_players_xp ON players(xp DESC) WHERE is_deleted = FALSE;

CREATE TABLE player_aliases (
    id         SERIAL PRIMARY KEY,
    player_id  INT NOT NULL REFERENCES players(id) ON DELETE CASCADE,
    alias      VARCHAR(255) NOT NULL,
    source     VARCHAR(16) NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX idx_player_aliases_alias ON player_aliases(LOWER(TRIM(alias)));
CREATE INDEX idx_player_aliases_player_id ON player_aliases(player_id);

CREATE TABLE player_nickname_history (
    id         SERIAL PRIMARY KEY,
    player_id  INT NOT NULL REFERENCES players(id) ON DELETE CASCADE,
    old_name   VARCHAR(255) NOT NULL,
    new_name   VARCHAR(255) NOT NULL,
    changed_at TIMESTAMPTZ DEFAULT NOW()
);

CREATE INDEX idx_nickname_history_player_id ON player_nickname_history(player_id);

-- =====================================================================
-- Lobby mixes, bets, MMR history, and parsed match scoreboards
-- =====================================================================

CREATE TABLE lobby_matches (
    id                 SERIAL PRIMARY KEY,
    guild_id           VARCHAR(64) NOT NULL,
    captain_a_id       INT NOT NULL REFERENCES players(id),
    captain_b_id       INT NOT NULL REFERENCES players(id),
    team_a_ids         INT[] NOT NULL DEFAULT '{}',
    team_b_ids         INT[] NOT NULL DEFAULT '{}',
    winner             VARCHAR(8) DEFAULT NULL
        CHECK (winner IS NULL OR winner IN ('Team A', 'Team B')),
    status             VARCHAR(16) NOT NULL DEFAULT 'ACTIVE'
        CHECK (status IN ('ACTIVE', 'PROCESSING', 'FINISHED')),
    created_at         TIMESTAMPTZ DEFAULT NOW(),
    thread_id          VARCHAR(64),
    betting_open       BOOLEAN DEFAULT FALSE,
    mvp_name           VARCHAR(255),
    svp_name           VARCHAR(255),
    betting_closes_at  TIMESTAMPTZ,
    discord_channel_id VARCHAR(64),
    discord_message_id VARCHAR(64)
);

CREATE INDEX idx_lobby_matches_guild_id ON lobby_matches(guild_id);
CREATE INDEX idx_lobby_matches_status ON lobby_matches(status);
CREATE INDEX idx_lobby_matches_thread_id ON lobby_matches(thread_id);
CREATE INDEX idx_lobby_matches_betting_open ON lobby_matches(betting_closes_at) WHERE betting_open;

CREATE TABLE match_bets (
    id          SERIAL PRIMARY KEY,
    match_id    INT NOT NULL REFERENCES lobby_matches(id) ON DELETE CASCADE,
    player_id   INT NOT NULL REFERENCES players(id) ON DELETE CASCADE,
    team_chosen VARCHAR(8) NOT NULL CHECK (team_chosen IN ('Team A', 'Team B')),
    amount      INT NOT NULL CHECK (amount > 0),
    insured     BOOLEAN NOT NULL DEFAULT FALSE,
    created_at  TIMESTAMPTZ DEFAULT NOW(),
    settled_at  TIMESTAMPTZ,
    payout      INT NOT NULL DEFAULT 0
);

CREATE INDEX idx_match_bets_match_id ON match_bets(match_id);
CREATE INDEX idx_match_bets_player_id ON match_bets(player_id);
CREATE INDEX idx_match_bets_unsettled ON match_bets(match_id) WHERE settled_at IS NULL;
CREATE UNIQUE INDEX idx_match_bets_one_per_player ON match_bets(match_id, player_id) WHERE settled_at IS NULL;

-- =====================================================================
-- Economy: currency ledger, shop catalog, and shop orders
-- =====================================================================

CREATE TABLE currency_ledger (
    id         SERIAL PRIMARY KEY,
    player_id  INT NOT NULL REFERENCES players(id) ON DELETE CASCADE,
    amount     INT NOT NULL,
    balance    INT NOT NULL,
    reason     VARCHAR(32) NOT NULL,
    ref_key    VARCHAR(128),
    note       TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_currency_ledger_player ON currency_ledger(player_id, created_at DESC);
CREATE UNIQUE INDEX idx_currency_ledger_idempotent
    ON currency_ledger(player_id, reason, ref_key)
    WHERE ref_key IS NOT NULL;

CREATE TABLE shop_items (
    id          SERIAL PRIMARY KEY,
    code        VARCHAR(64) NOT NULL UNIQUE,
    name        VARCHAR(128) NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    kind        VARCHAR(32) NOT NULL
        CHECK (kind IN ('title', 'profile_color', 'discord_role', 'bet_insurance', 'raffle_ticket', 'prize')),
    price       INT NOT NULL CHECK (price > 0),
    payload     TEXT NOT NULL DEFAULT '',
    stock       INT CHECK (stock IS NULL OR stock >= 0),
    enabled     BOOLEAN NOT NULL DEFAULT TRUE,
    sort_order  INT NOT NULL DEFAULT 100,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

INSERT INTO shop_items (code, name, description, kind, price, payload, sort_order) VALUES
    ('custom_title',  'Кастомный титул в профиле',   'Свой уникальный титул в /profile и таблице лидеров (до 40 символов)', 'title',         750, '',       10),
    ('color_gold',    'Золотая рамка профиля',       'Золотой цвет карточки /profile (#F1C40F)',                              'profile_color', 400, 'F1C40F', 20),
    ('color_crimson', 'Алая рамка профиля',          'Алый цвет карточки /profile (#E74C3C)',                                 'profile_color', 400, 'E74C3C', 21),
    ('color_violet',  'Неоновая рамка профиля',      'Фиолетово-неоновый цвет карточки /profile (#9B59B6)',                   'profile_color', 400, '9B59B6', 22),
    ('color_emerald', 'Изумрудная рамка профиля',    'Изумрудный цвет карточки /profile (#2ECC71)',                           'profile_color', 400, '2ECC71', 23),
    ('bet_insurance', 'Страховка ставки (50%)',      'Одноразовый купон: возвращает 50% ставки при проигрыше',                'bet_insurance',  75, '',       30),
    ('raffle_ticket', 'Билет розыгрыша алмазов',     'Участие в розыгрыше алмазов MLBB (больше билетов — выше шанс)',        'raffle_ticket', 250, '',       35)
ON CONFLICT (code) DO NOTHING;

CREATE TABLE shop_orders (
    id           SERIAL PRIMARY KEY,
    player_id    INT NOT NULL REFERENCES players(id) ON DELETE CASCADE,
    item_id      INT NOT NULL REFERENCES shop_items(id) ON DELETE RESTRICT,
    item_name    VARCHAR(128) NOT NULL,
    item_kind    VARCHAR(32) NOT NULL,
    price_paid   INT NOT NULL,
    custom_input TEXT NOT NULL DEFAULT '',
    status       VARCHAR(24) NOT NULL DEFAULT 'fulfilled'
        CHECK (status IN ('pending', 'fulfilled', 'cancelled')),
    handled_by   VARCHAR(64),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    resolved_at  TIMESTAMPTZ
);

CREATE INDEX idx_shop_orders_player ON shop_orders(player_id, created_at DESC);
CREATE INDEX idx_shop_orders_pending ON shop_orders(status) WHERE status = 'pending';

-- =====================================================================
-- MMR history and OCR-parsed match scoreboards
-- =====================================================================

CREATE TABLE mmr_history (
    id          SERIAL PRIMARY KEY,
    player_id   INT NOT NULL REFERENCES players(id) ON DELETE CASCADE,
    match_id    INT REFERENCES lobby_matches(id) ON DELETE SET NULL,
    mmr_before  INT NOT NULL,
    mmr_after   INT NOT NULL,
    delta       INT NOT NULL,
    created_at  TIMESTAMPTZ DEFAULT NOW(),
    base_delta  INT NOT NULL DEFAULT 0,
    kda_mod     INT NOT NULL DEFAULT 0,
    medal_bonus INT NOT NULL DEFAULT 0
);

CREATE INDEX idx_mmr_history_player ON mmr_history(player_id, created_at DESC);
CREATE UNIQUE INDEX idx_mmr_history_player_match ON mmr_history(player_id, match_id) WHERE match_id IS NOT NULL;

CREATE TABLE matches (
    id              SERIAL PRIMARY KEY,
    file_hash       VARCHAR(255) NOT NULL UNIQUE,
    match_signature TEXT NOT NULL UNIQUE,
    created_at      TIMESTAMPTZ DEFAULT NOW(),
    is_deleted      BOOLEAN DEFAULT FALSE,
    deleted_at      TIMESTAMPTZ,
    mvp_player_id   INT REFERENCES players(id),
    svp_player_id   INT REFERENCES players(id),
    lobby_match_id  INT REFERENCES lobby_matches(id) ON DELETE SET NULL
);

CREATE INDEX idx_matches_is_deleted ON matches(is_deleted);
CREATE INDEX idx_matches_mvp_player_id ON matches(mvp_player_id) WHERE mvp_player_id IS NOT NULL;
CREATE INDEX idx_matches_svp_player_id ON matches(svp_player_id) WHERE svp_player_id IS NOT NULL;
CREATE UNIQUE INDEX idx_matches_lobby_match_id ON matches(lobby_match_id)
    WHERE lobby_match_id IS NOT NULL AND is_deleted = FALSE;

CREATE TABLE player_results (
    id          SERIAL PRIMARY KEY,
    match_id    INT REFERENCES matches(id) ON DELETE CASCADE,
    player_name VARCHAR(255) NOT NULL,
    result      VARCHAR(10) NOT NULL,
    kills       INT DEFAULT 0,
    deaths      INT DEFAULT 0,
    assists     INT DEFAULT 0,
    champion    VARCHAR(255),
    is_deleted  BOOLEAN DEFAULT FALSE,
    player_id   INT NOT NULL,
    CONSTRAINT fk_player_results_player_id FOREIGN KEY (player_id) REFERENCES players(id)
);

CREATE INDEX idx_player_results_is_deleted ON player_results(is_deleted);
CREATE INDEX idx_player_results_player_id ON player_results(player_id);

-- =====================================================================
-- Quests (daily/weekly progress & idempotent claims)
-- =====================================================================

CREATE TABLE player_quest_progress (
    player_id  INT NOT NULL REFERENCES players(id) ON DELETE CASCADE,
    period_key VARCHAR(32) NOT NULL,
    quest_code VARCHAR(64) NOT NULL,
    progress   INT NOT NULL DEFAULT 0 CHECK (progress >= 0),
    claimed_at TIMESTAMPTZ,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (player_id, period_key, quest_code)
);

CREATE INDEX idx_player_quest_progress_period ON player_quest_progress(period_key);

-- =====================================================================
-- Ranked seasons & Hall of Fame standings
-- =====================================================================

CREATE TABLE seasons (
    id             SERIAL PRIMARY KEY,
    number         INT NOT NULL UNIQUE,
    name           VARCHAR(100) NOT NULL,
    status         VARCHAR(16) NOT NULL DEFAULT 'ACTIVE'
        CHECK (status IN ('ACTIVE', 'ARCHIVED')),
    started_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    ended_at       TIMESTAMPTZ,
    matches_played INT NOT NULL DEFAULT 0,
    mmr_reset_mode VARCHAR(16) NOT NULL DEFAULT 'full'
        CHECK (mmr_reset_mode IN ('full', 'soft', 'none')),
    closed_by      VARCHAR(64)
);

CREATE UNIQUE INDEX idx_seasons_one_active ON seasons(status) WHERE status = 'ACTIVE';

INSERT INTO seasons (number, name, status, started_at)
VALUES (
    1,
    'Сезон 1',
    'ACTIVE',
    COALESCE(
        NULLIF((SELECT value FROM bot_settings WHERE key = 'season_start_date'), '')::timestamptz,
        NOW()
    )
)
ON CONFLICT (number) DO NOTHING;

CREATE TABLE season_standings (
    id           SERIAL PRIMARY KEY,
    season_id    INT NOT NULL REFERENCES seasons(id) ON DELETE CASCADE,
    rank         INT NOT NULL CHECK (rank > 0),
    player_id    INT NOT NULL REFERENCES players(id) ON DELETE CASCADE,
    player_name  VARCHAR(255) NOT NULL,
    final_mmr    INT NOT NULL,
    tier         VARCHAR(32) NOT NULL,
    matches      INT NOT NULL DEFAULT 0,
    wins         INT NOT NULL DEFAULT 0,
    losses       INT NOT NULL DEFAULT 0,
    mvp_count    INT NOT NULL DEFAULT 0,
    svp_count    INT NOT NULL DEFAULT 0,
    kda          DOUBLE PRECISION NOT NULL DEFAULT 0,
    reward_coins INT NOT NULL DEFAULT 0,
    UNIQUE (season_id, player_id),
    UNIQUE (season_id, rank)
);

CREATE INDEX idx_season_standings_player ON season_standings(player_id, rank);

-- =====================================================================
-- Community activities (1v1 duels, hero quiz, post-match commends)
-- =====================================================================

CREATE TABLE player_activity_stats (
    discord_id        VARCHAR(64) PRIMARY KEY,
    duel_wins         INT NOT NULL DEFAULT 0,
    duel_losses       INT NOT NULL DEFAULT 0,
    quiz_wins         INT NOT NULL DEFAULT 0,
    commends_received INT NOT NULL DEFAULT 0,
    commends_given    INT NOT NULL DEFAULT 0,
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE activity_commends (
    match_id        INT NOT NULL,
    from_discord_id VARCHAR(64) NOT NULL,
    to_discord_id   VARCHAR(64) NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (match_id, from_discord_id)
);

CREATE INDEX idx_activity_commends_to ON activity_commends(to_discord_id);
