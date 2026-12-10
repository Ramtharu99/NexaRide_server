-- Bookings, pricing, payments, refunds, notifications, reviews, favorites,
-- support and audit logging (PRD §11-§19, §22).

CREATE EXTENSION IF NOT EXISTS btree_gist; -- for the double-booking exclusion constraint

-- ------------------------------------------------------------------ bookings

CREATE TABLE bookings (
    id               UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    code             TEXT        NOT NULL UNIQUE,            -- human-friendly reference, e.g. NR-7KQ2M9XD
    customer_id      UUID        NOT NULL REFERENCES users (id),
    provider_id      UUID        NOT NULL REFERENCES provider_profiles (user_id),
    vehicle_id       UUID        NOT NULL REFERENCES vehicles (id),
    pickup_at        TIMESTAMPTZ NOT NULL,
    return_at        TIMESTAMPTZ NOT NULL,
    pickup_location  TEXT        NOT NULL,
    return_location  TEXT,                                   -- NULL = same as pickup
    customer_note    TEXT,
    rental_days      INT         NOT NULL CHECK (rental_days > 0),
    price_per_day    INT         NOT NULL,                   -- whole NPR, copied from the vehicle at booking time
    base_amount      INT         NOT NULL,
    extra_fees       INT         NOT NULL DEFAULT 0,
    discount_amount  INT         NOT NULL DEFAULT 0,
    service_fee      INT         NOT NULL DEFAULT 0,
    tax_amount       INT         NOT NULL DEFAULT 0,
    total_amount     INT         NOT NULL CHECK (total_amount > 0),
    provider_payout  INT         NOT NULL,                   -- what the provider earns (excludes platform fee and tax)
    currency         TEXT        NOT NULL DEFAULT 'NPR',
    status           TEXT        NOT NULL DEFAULT 'pending'
                     CHECK (status IN ('pending', 'accepted', 'rejected', 'awaiting_payment', 'confirmed',
                                       'active', 'completed', 'cancelled', 'expired')),
    payment_status   TEXT        NOT NULL DEFAULT 'unpaid'
                     CHECK (payment_status IN ('unpaid', 'pending', 'paid', 'refund_pending', 'refunded', 'partially_refunded')),
    status_reason    TEXT,
    response_due_at  TIMESTAMPTZ NOT NULL,                   -- provider must answer before this
    payment_due_at   TIMESTAMPTZ,                            -- set on accept; the hold expires after it
    accepted_at      TIMESTAMPTZ,
    confirmed_at     TIMESTAMPTZ,
    started_at       TIMESTAMPTZ,
    completed_at     TIMESTAMPTZ,
    cancelled_at     TIMESTAMPTZ,
    cancelled_by     UUID REFERENCES users (id),
    reminder_sent_at TIMESTAMPTZ,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (return_at > pickup_at),
    -- Two bookings that hold the vehicle can never overlap, even under concurrent requests.
    CONSTRAINT bookings_no_overlap EXCLUDE USING gist (
        vehicle_id WITH =, tstzrange(pickup_at, return_at) WITH &&
    ) WHERE (status IN ('accepted', 'awaiting_payment', 'confirmed', 'active'))
);

CREATE INDEX bookings_customer_idx ON bookings (customer_id, created_at DESC);
CREATE INDEX bookings_provider_idx ON bookings (provider_id, created_at DESC);
CREATE INDEX bookings_vehicle_idx ON bookings (vehicle_id, pickup_at);
CREATE INDEX bookings_status_idx ON bookings (status);

CREATE TABLE booking_status_history (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    booking_id  UUID        NOT NULL REFERENCES bookings (id) ON DELETE CASCADE,
    from_status TEXT,
    to_status   TEXT        NOT NULL,
    reason      TEXT,
    actor_id    UUID REFERENCES users (id),           -- NULL = system (expiry job, payment callback)
    actor_role  TEXT,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX booking_status_history_booking_idx ON booking_status_history (booking_id, created_at);

-- Price snapshot so later price changes never alter an existing booking (PRD §12).
CREATE TABLE booking_quotes (
    booking_id       UUID PRIMARY KEY REFERENCES bookings (id) ON DELETE CASCADE,
    vehicle_snapshot JSONB       NOT NULL,
    line_items       JSONB       NOT NULL,
    pricing_policy   JSONB       NOT NULL,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- ------------------------------------------------------------------ payments

CREATE TABLE payments (
    id                    UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    booking_id            UUID        NOT NULL REFERENCES bookings (id),
    customer_id           UUID        NOT NULL REFERENCES users (id),
    provider              TEXT        NOT NULL CHECK (provider IN ('esewa')),
    reference             TEXT        NOT NULL UNIQUE,  -- our unique id sent to the gateway (transaction_uuid / purchase_order_id)
    amount                INT         NOT NULL CHECK (amount > 0), -- whole NPR
    currency              TEXT        NOT NULL DEFAULT 'NPR',
    status                TEXT        NOT NULL DEFAULT 'initiated'
                          CHECK (status IN ('initiated', 'pending', 'successful', 'failed', 'cancelled', 'refunded', 'partially_refunded')),
    gateway_token         TEXT,        -- reserved for token-based gateways
    gateway_transaction_id TEXT,       -- eSewa ref_id
    payment_url           TEXT,
    failure_reason        TEXT,
    refunded_amount       INT         NOT NULL DEFAULT 0,
    verified_at           TIMESTAMPTZ,
    expires_at            TIMESTAMPTZ NOT NULL,
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX payments_booking_idx ON payments (booking_id);
CREATE INDEX payments_customer_idx ON payments (customer_id, created_at DESC);
CREATE INDEX payments_status_idx ON payments (status, created_at);
CREATE UNIQUE INDEX payments_gateway_txn_key ON payments (provider, gateway_transaction_id) WHERE gateway_transaction_id IS NOT NULL;
-- At most one successful payment per booking (duplicate-payment protection).
CREATE UNIQUE INDEX payments_one_success_per_booking ON payments (booking_id)
    WHERE status IN ('successful', 'refunded', 'partially_refunded');

-- Every callback and verification response, for audit and dispute handling.
CREATE TABLE payment_events (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    payment_id UUID        REFERENCES payments (id) ON DELETE CASCADE,
    source     TEXT        NOT NULL, -- callback / verify / reconcile / initiate
    event_type TEXT        NOT NULL,
    payload    JSONB       NOT NULL DEFAULT '{}',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX payment_events_payment_idx ON payment_events (payment_id, created_at);

CREATE TABLE refunds (
    id                 UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    payment_id         UUID        NOT NULL REFERENCES payments (id),
    booking_id         UUID        NOT NULL REFERENCES bookings (id),
    requested_by       UUID REFERENCES users (id),  -- NULL = created automatically on cancellation
    amount             INT         NOT NULL CHECK (amount > 0),
    reason             TEXT        NOT NULL,
    status             TEXT        NOT NULL DEFAULT 'requested'
                       CHECK (status IN ('requested', 'approved', 'rejected', 'completed')),
    admin_note         TEXT,
    gateway_reference  TEXT,        -- refund reference from the eSewa merchant portal
    reviewed_by        UUID REFERENCES users (id),
    reviewed_at        TIMESTAMPTZ,
    completed_at       TIMESTAMPTZ,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX refunds_status_idx ON refunds (status, created_at);
CREATE INDEX refunds_payment_idx ON refunds (payment_id);
-- One open refund per payment at a time.
CREATE UNIQUE INDEX refunds_one_open_per_payment ON refunds (payment_id) WHERE status IN ('requested', 'approved');

-- ------------------------------------------------------------------ notifications

CREATE TABLE device_tokens (
    id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id      UUID        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    token        TEXT        NOT NULL UNIQUE,
    platform     TEXT        NOT NULL CHECK (platform IN ('ios', 'android', 'web')),
    device_name  TEXT,
    app_version  TEXT,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX device_tokens_user_idx ON device_tokens (user_id);

CREATE TABLE notifications (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id         UUID        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    type            TEXT        NOT NULL,
    title           TEXT        NOT NULL,
    body            TEXT        NOT NULL,
    entity_type     TEXT,       -- booking / vehicle / payment / review / support_ticket / provider
    entity_id       UUID,
    read_at         TIMESTAMPTZ,
    push_status     TEXT        NOT NULL DEFAULT 'pending'
                    CHECK (push_status IN ('pending', 'sent', 'failed', 'no_devices', 'disabled')),
    push_attempts   INT         NOT NULL DEFAULT 0,
    push_error      TEXT,
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    sent_at         TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX notifications_user_idx ON notifications (user_id, created_at DESC);
CREATE INDEX notifications_unread_idx ON notifications (user_id) WHERE read_at IS NULL;
CREATE INDEX notifications_push_queue_idx ON notifications (next_attempt_at) WHERE push_status = 'pending';

CREATE TABLE announcements (
    id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    title        TEXT        NOT NULL,
    body         TEXT        NOT NULL,
    audience     TEXT        NOT NULL CHECK (audience IN ('all', 'customers', 'providers', 'users')),
    user_ids     UUID[],
    scheduled_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    status       TEXT        NOT NULL DEFAULT 'scheduled' CHECK (status IN ('scheduled', 'sent', 'cancelled')),
    recipients   INT         NOT NULL DEFAULT 0,
    created_by   UUID REFERENCES users (id),
    sent_at      TIMESTAMPTZ,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX announcements_due_idx ON announcements (scheduled_at) WHERE status = 'scheduled';

-- ------------------------------------------------------------------ reviews & favorites

CREATE TABLE reviews (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    booking_id    UUID        NOT NULL UNIQUE REFERENCES bookings (id), -- one review per booking
    vehicle_id    UUID        NOT NULL REFERENCES vehicles (id),
    customer_id   UUID        NOT NULL REFERENCES users (id),
    rating        INT         NOT NULL CHECK (rating BETWEEN 1 AND 5),
    comment       TEXT        NOT NULL DEFAULT '',
    is_hidden     BOOLEAN     NOT NULL DEFAULT false,
    hidden_reason TEXT,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX reviews_vehicle_idx ON reviews (vehicle_id, created_at DESC) WHERE NOT is_hidden;

CREATE TABLE favorites (
    user_id    UUID        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    vehicle_id UUID        NOT NULL REFERENCES vehicles (id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, vehicle_id)
);

-- ------------------------------------------------------------------ support

CREATE TABLE support_tickets (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id     UUID        NOT NULL REFERENCES users (id),
    category    TEXT        NOT NULL CHECK (category IN ('booking', 'payment', 'vehicle', 'account', 'provider', 'other')),
    subject     TEXT        NOT NULL,
    status      TEXT        NOT NULL DEFAULT 'open'
                CHECK (status IN ('open', 'in_progress', 'waiting_for_customer', 'resolved', 'closed')),
    booking_id  UUID REFERENCES bookings (id),
    closed_at   TIMESTAMPTZ,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX support_tickets_user_idx ON support_tickets (user_id, updated_at DESC);
CREATE INDEX support_tickets_status_idx ON support_tickets (status, updated_at DESC);

CREATE TABLE support_messages (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    ticket_id   UUID        NOT NULL REFERENCES support_tickets (id) ON DELETE CASCADE,
    sender_id   UUID        NOT NULL REFERENCES users (id),
    sender_role TEXT        NOT NULL,
    body        TEXT        NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX support_messages_ticket_idx ON support_messages (ticket_id, created_at);

CREATE TABLE support_attachments (
    id                UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    message_id        UUID        NOT NULL REFERENCES support_messages (id) ON DELETE CASCADE,
    storage_key       TEXT        NOT NULL,
    original_filename TEXT        NOT NULL,
    content_type      TEXT        NOT NULL,
    size_bytes        BIGINT      NOT NULL,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX support_attachments_message_idx ON support_attachments (message_id);

-- ------------------------------------------------------------------ audit & jobs

CREATE TABLE audit_logs (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    actor_id    UUID REFERENCES users (id),
    actor_role  TEXT,
    action      TEXT        NOT NULL,  -- e.g. "POST /admin/vehicles/:id/approve"
    entity_type TEXT,
    entity_id   TEXT,
    before      JSONB,
    after       JSONB,
    request     JSONB,                 -- sanitized request body
    status_code INT         NOT NULL,
    ip_address  TEXT,
    user_agent  TEXT,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX audit_logs_created_idx ON audit_logs (created_at DESC);
CREATE INDEX audit_logs_entity_idx ON audit_logs (entity_type, entity_id, created_at DESC);
CREATE INDEX audit_logs_actor_idx ON audit_logs (actor_id, created_at DESC);

-- Last run time of periodic jobs that must run at most once per interval across instances.
CREATE TABLE job_runs (
    name        TEXT PRIMARY KEY,
    last_run_at TIMESTAMPTZ NOT NULL
);
