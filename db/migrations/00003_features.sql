-- +goose Up
-- 運営が商品を選んで見せる特集
CREATE TABLE features (
    id              uuid PRIMARY KEY,
    idempotency_key text NOT NULL UNIQUE,
    title           text NOT NULL,
    lead            text NOT NULL,
    image_url       text NOT NULL,
    -- 見出し、文、商品のID、勧める理由
    sections        jsonb NOT NULL,
    -- NULL なら、公開した時刻から始まる
    starts_at       timestamptz,
    -- NULL なら、公開をやめるまで続く
    ends_at         timestamptz CHECK (ends_at > starts_at),
    priority        integer NOT NULL,
    -- NULL なら下書き
    published_at    timestamptz,
    revision        bigint NOT NULL DEFAULT 1,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX features_published ON features (priority DESC, (coalesce(starts_at, published_at)) DESC) WHERE published_at IS NOT NULL;

-- +goose Down
DROP TABLE features;
