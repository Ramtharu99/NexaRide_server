-- Providers, categories, vehicles, media and availability (PRD §7, §8, §9, §10, §15).

CREATE TABLE provider_profiles (
    user_id                      UUID PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    business_name                TEXT        NOT NULL,
    contact_phone                TEXT        NOT NULL,
    contact_email                TEXT        NOT NULL,
    address                      TEXT        NOT NULL,
    city                         TEXT        NOT NULL,
    business_registration_number TEXT,
    status                       TEXT        NOT NULL DEFAULT 'pending'
                                 CHECK (status IN ('pending', 'under_review', 'approved', 'rejected', 'suspended')),
    status_reason                TEXT,
    reviewed_by                  UUID REFERENCES users (id),
    reviewed_at                  TIMESTAMPTZ,
    created_at                   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at                   TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX provider_profiles_status_idx ON provider_profiles (status);

CREATE TABLE vehicle_categories (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name        TEXT        NOT NULL,
    slug        TEXT        NOT NULL UNIQUE,
    description TEXT,
    sort_order  INT         NOT NULL DEFAULT 0,
    is_active   BOOLEAN     NOT NULL DEFAULT true,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

INSERT INTO vehicle_categories (name, slug, sort_order) VALUES
    ('Cars', 'cars', 1),
    ('Motorcycles', 'motorcycles', 2),
    ('Scooters', 'scooters', 3),
    ('SUVs', 'suvs', 4),
    ('Vans', 'vans', 5),
    ('Jeeps', 'jeeps', 6);

CREATE TABLE vehicles (
    id                  UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    provider_id         UUID             NOT NULL REFERENCES provider_profiles (user_id),
    category_id         UUID             NOT NULL REFERENCES vehicle_categories (id),
    name                TEXT             NOT NULL,
    brand               TEXT             NOT NULL,
    model               TEXT             NOT NULL,
    manufacturing_year  INT              NOT NULL CHECK (manufacturing_year BETWEEN 1950 AND 2100),
    registration_number TEXT             NOT NULL,
    fuel_type           TEXT             NOT NULL CHECK (fuel_type IN ('petrol', 'diesel', 'electric', 'hybrid')),
    transmission        TEXT             NOT NULL CHECK (transmission IN ('manual', 'automatic')),
    seating_capacity    INT              NOT NULL CHECK (seating_capacity BETWEEN 1 AND 60),
    price_per_day       INT              NOT NULL CHECK (price_per_day > 0), -- whole NPR
    description         TEXT             NOT NULL DEFAULT '',
    location            TEXT             NOT NULL,
    city                TEXT             NOT NULL,
    latitude            DOUBLE PRECISION NOT NULL CHECK (latitude BETWEEN -90 AND 90),
    longitude           DOUBLE PRECISION NOT NULL CHECK (longitude BETWEEN -180 AND 180),
    available_from      DATE,            -- optional window the provider offers the vehicle in
    available_until     DATE,
    status              TEXT             NOT NULL DEFAULT 'draft'
                        CHECK (status IN ('draft', 'pending_approval', 'approved', 'rejected', 'suspended', 'inactive')),
    status_reason       TEXT,            -- latest rejection / suspension reason
    rating_avg          DOUBLE PRECISION NOT NULL DEFAULT 0, -- maintained by the reviews module
    rating_count        INT              NOT NULL DEFAULT 0,
    booking_count       INT              NOT NULL DEFAULT 0, -- maintained by the bookings module ("most popular")
    submitted_at        TIMESTAMPTZ,
    approved_at         TIMESTAMPTZ,
    created_at          TIMESTAMPTZ      NOT NULL DEFAULT now(),
    updated_at          TIMESTAMPTZ      NOT NULL DEFAULT now(),
    deleted_at          TIMESTAMPTZ,
    CHECK (available_until IS NULL OR available_from IS NULL OR available_until >= available_from)
);

CREATE UNIQUE INDEX vehicles_registration_number_key ON vehicles (registration_number) WHERE deleted_at IS NULL;
CREATE INDEX vehicles_provider_id_idx ON vehicles (provider_id) WHERE deleted_at IS NULL;
CREATE INDEX vehicles_category_id_idx ON vehicles (category_id);
CREATE INDEX vehicles_status_idx ON vehicles (status) WHERE deleted_at IS NULL;
-- Search over published listings (PRD §9.3).
CREATE INDEX vehicles_search_idx ON vehicles (category_id, price_per_day) WHERE status = 'approved' AND deleted_at IS NULL;
CREATE INDEX vehicles_search_city_idx ON vehicles (lower(city)) WHERE status = 'approved' AND deleted_at IS NULL;
CREATE INDEX vehicles_search_geo_idx ON vehicles (latitude, longitude) WHERE status = 'approved' AND deleted_at IS NULL;
CREATE INDEX vehicles_created_at_idx ON vehicles (created_at DESC) WHERE status = 'approved' AND deleted_at IS NULL;

-- Approval / moderation trail (PRD §8.4: store rejection reasons and admin actions).
CREATE TABLE vehicle_status_history (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    vehicle_id  UUID        NOT NULL REFERENCES vehicles (id) ON DELETE CASCADE,
    from_status TEXT,
    to_status   TEXT        NOT NULL,
    reason      TEXT,
    actor_id    UUID REFERENCES users (id),
    actor_role  TEXT,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX vehicle_status_history_vehicle_idx ON vehicle_status_history (vehicle_id, created_at DESC);

CREATE TABLE vehicle_images (
    id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    vehicle_id   UUID        NOT NULL REFERENCES vehicles (id) ON DELETE CASCADE,
    storage_key  TEXT        NOT NULL,
    content_type TEXT        NOT NULL,
    size_bytes   BIGINT      NOT NULL,
    is_primary   BOOLEAN     NOT NULL DEFAULT false,
    sort_order   INT         NOT NULL DEFAULT 0,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX vehicle_images_vehicle_idx ON vehicle_images (vehicle_id, sort_order);
CREATE UNIQUE INDEX vehicle_images_one_primary ON vehicle_images (vehicle_id) WHERE is_primary;

-- Private documents: never publicly served.
CREATE TABLE vehicle_documents (
    id                UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    vehicle_id        UUID        NOT NULL REFERENCES vehicles (id) ON DELETE CASCADE,
    document_type     TEXT        NOT NULL CHECK (document_type IN ('registration', 'insurance', 'pollution', 'other')),
    storage_key       TEXT        NOT NULL,
    original_filename TEXT        NOT NULL,
    content_type      TEXT        NOT NULL,
    size_bytes        BIGINT      NOT NULL,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX vehicle_documents_vehicle_idx ON vehicle_documents (vehicle_id);

-- Provider-blocked periods (PRD §10). Half-open interval [start_at, end_at).
CREATE TABLE vehicle_blocked_dates (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    vehicle_id UUID        NOT NULL REFERENCES vehicles (id) ON DELETE CASCADE,
    start_at   TIMESTAMPTZ NOT NULL,
    end_at     TIMESTAMPTZ NOT NULL,
    reason     TEXT,
    created_by UUID REFERENCES users (id),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (end_at > start_at)
);

CREATE INDEX vehicle_blocked_dates_vehicle_idx ON vehicle_blocked_dates (vehicle_id, start_at, end_at);
