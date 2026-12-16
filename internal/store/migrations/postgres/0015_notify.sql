-- Notification channels of an orbit. Email goes through the instance-wide
-- SMTP server from the environment and needs no row; a Telegram bot belongs
-- to the orbit. The bot token is sealed with the orbit data key.
CREATE TABLE orbit_channels (
    orbit_id              TEXT PRIMARY KEY REFERENCES orbits(id) ON DELETE CASCADE,
    telegram_token_sealed BYTEA,
    -- the bot's @username from getMe, shown instead of the token
    telegram_bot_name     TEXT NOT NULL DEFAULT '',
    updated_by            TEXT NOT NULL,
    updated_at            BIGINT NOT NULL
);
