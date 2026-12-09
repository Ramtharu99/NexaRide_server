-- Auth & user tables (PRD §5, §6, §22). gen_random_uuid() is built in since PostgreSQL 13.

CREATE TABLE users (
    id                UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    full_name         TEXT        NOT NULL,
    email             TEXT,                       -- normalized lower-case; may be an Apple private relay address
    phone             TEXT,
    avatar_url        TEXT,
    role              TEXT        NOT NULL DEFAULT 'customer'
                      CHECK (role IN ('customer', 'provider', 'admin')),
    status            TEXT        NOT NULL DEFAULT 'pending_verification'
                      CHECK (status IN ('active', 'pending_verification', 'suspended', 'deactivated', 'deletion_requested')),
    auth_provider     TEXT        NOT NULL CHECK (auth_provider IN ('email', 'google', 'apple')),
    email_verified_at TIMESTAMPTZ,
    terms_accepted_at TIMESTAMPTZ,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    deleted_at        TIMESTAMPTZ
);

CREATE UNIQUE INDEX users_email_key ON users (email) WHERE email IS NOT NULL AND deleted_at IS NULL;
CREATE INDEX users_status_idx ON users (status);

-- Sensitive credential data kept apart from the public profile (PRD §6.1).
CREATE TABLE user_credentials (
    user_id             UUID PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    password_hash       TEXT        NOT NULL,
    password_changed_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- External identities (Google, Apple).
CREATE TABLE user_identities (
    id               UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id          UUID        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    provider         TEXT        NOT NULL CHECK (provider IN ('google', 'apple')),
    provider_subject TEXT        NOT NULL,
    email            TEXT,
    is_private_email BOOLEAN     NOT NULL DEFAULT false,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_used_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (provider, provider_subject),
    UNIQUE (user_id, provider)
);

-- One row per device login.
CREATE TABLE user_sessions (
    id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id        UUID        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    device_name    TEXT,
    user_agent     TEXT,
    ip_address     TEXT,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_used_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at     TIMESTAMPTZ NOT NULL,
    revoked_at     TIMESTAMPTZ,
    revoked_reason TEXT
);

CREATE INDEX user_sessions_user_active_idx ON user_sessions (user_id) WHERE revoked_at IS NULL;

-- Every refresh token ever issued for a session. Only the current one has
-- rotated_at IS NULL; presenting a rotated token signals theft (reuse detection).
CREATE TABLE session_refresh_tokens (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    session_id UUID        NOT NULL REFERENCES user_sessions (id) ON DELETE CASCADE,
    token_hash TEXT        NOT NULL UNIQUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at TIMESTAMPTZ NOT NULL,
    rotated_at TIMESTAMPTZ
);

CREATE INDEX session_refresh_tokens_session_idx ON session_refresh_tokens (session_id);

CREATE TABLE email_verifications (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id    UUID        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    token_hash TEXT        NOT NULL UNIQUE,
    expires_at TIMESTAMPTZ NOT NULL,
    used_at    TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX email_verifications_user_idx ON email_verifications (user_id);

CREATE TABLE password_resets (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id    UUID        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    token_hash TEXT        NOT NULL UNIQUE,
    expires_at TIMESTAMPTZ NOT NULL,
    used_at    TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX password_resets_user_idx ON password_resets (user_id);
