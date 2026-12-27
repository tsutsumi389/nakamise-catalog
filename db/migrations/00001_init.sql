-- +goose Up
-- 店舗の状態の写し。seller のイベントで更新する。
CREATE TABLE shops (
    shop_id  text PRIMARY KEY,
    status   text NOT NULL CHECK (status IN ('active', 'suspended', 'closed')),
    revision bigint NOT NULL
);

CREATE TABLE categories (
    id        uuid PRIMARY KEY,
    name      text NOT NULL,
    parent_id uuid REFERENCES categories,
    UNIQUE NULLS NOT DISTINCT (parent_id, name)
);

CREATE TABLE products (
    id              uuid PRIMARY KEY,
    shop_id         text NOT NULL,
    idempotency_key text NOT NULL,
    status          text NOT NULL CHECK (status IN ('draft', 'in_review', 'published', 'stopped', 'archived')),
    status_reason   text NOT NULL DEFAULT '',
    name            text NOT NULL,
    description     text NOT NULL,
    category_id     uuid NOT NULL REFERENCES categories,
    image_urls      text[] NOT NULL,
    tax_category    text NOT NULL CHECK (tax_category IN ('standard', 'reduced')),
    -- イベントに入れる、商品ごとに増える番号
    revision        bigint NOT NULL DEFAULT 1,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    UNIQUE (shop_id, idempotency_key)
);
CREATE INDEX products_shop ON products (shop_id, id DESC);
CREATE INDEX products_published ON products (id DESC) WHERE status = 'published';
CREATE INDEX products_in_review ON products (id) WHERE status = 'in_review';

CREATE TABLE skus (
    id         uuid PRIMARY KEY,
    product_id uuid NOT NULL REFERENCES products,
    shop_id    text NOT NULL,
    code       text NOT NULL,
    name       text NOT NULL,
    price_yen  bigint NOT NULL CHECK (price_yen > 0),
    active     boolean NOT NULL,
    position   integer NOT NULL,
    -- 1回の更新で番号を入れ替えられるよう、確定のときに確かめる
    CONSTRAINT skus_code UNIQUE (shop_id, code) DEFERRABLE INITIALLY DEFERRED
);
CREATE INDEX skus_product ON skus (product_id, position);

-- +goose Down
DROP TABLE skus, products, categories, shops;
