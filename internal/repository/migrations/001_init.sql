CREATE TABLE users (
    id            bigserial PRIMARY KEY,
    login         text        NOT NULL UNIQUE CHECK (char_length(login) BETWEEN 3 AND 32),
    password_hash text        NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE test_records (
    id         bigserial PRIMARY KEY,
    value      text        NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE image_orders (
    id           bigserial PRIMARY KEY,
    user_id      bigint           NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    area_name    text             NOT NULL CHECK (char_length(area_name) BETWEEN 1 AND 128),
    lat          double precision NOT NULL CHECK (lat BETWEEN -90 AND 90),
    lon          double precision NOT NULL CHECK (lon BETWEEN -180 AND 180),
    resolution_m double precision NOT NULL CHECK (resolution_m BETWEEN 0.3 AND 30),
    status       text             NOT NULL DEFAULT 'ordered'
        CHECK (status IN ('ordered', 'planned', 'capturing', 'processing', 'ready', 'failed')),
    image_url    text,
    -- момент успешной публикации в images.new; NULL = ещё не отправлен (повторит resender)
    published_at timestamptz,
    created_at   timestamptz      NOT NULL DEFAULT now(),
    updated_at   timestamptz      NOT NULL DEFAULT now()
);

CREATE INDEX image_orders_user_id_idx ON image_orders (user_id, id DESC);
CREATE INDEX image_orders_unpublished_idx ON image_orders (created_at) WHERE published_at IS NULL;
