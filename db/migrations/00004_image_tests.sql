-- +goose Up
-- 商品の1枚目の写真を2枚で比べる、A/Bテスト。見た人などの記録は analytics が持つ
CREATE TABLE image_tests (
    id              uuid PRIMARY KEY,
    shop_id         text NOT NULL,
    product_id      uuid NOT NULL REFERENCES products,
    idempotency_key text NOT NULL,
    -- 始めたときの1枚目と、試す写真
    image_url_a     text NOT NULL,
    image_url_b     text NOT NULL,
    started_at      timestamptz NOT NULL,
    ends_at         timestamptz NOT NULL CHECK (ends_at > started_at),
    -- NULL なら、まだ終えていない
    finished_at     timestamptz,
    -- 選んだ写真。途中で終わったときは NULL
    adopted         text CHECK (adopted IN ('a', 'b')),
    CHECK (adopted IS NULL OR finished_at IS NOT NULL),
    UNIQUE (shop_id, idempotency_key)
);
-- 1つの商品で行うテストは、1つずつ
CREATE UNIQUE INDEX image_tests_unfinished ON image_tests (product_id) WHERE finished_at IS NULL;
CREATE INDEX image_tests_shop ON image_tests (shop_id, id DESC);

-- +goose Down
DROP TABLE image_tests;
