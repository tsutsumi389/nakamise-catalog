-- +goose Up
-- のし、包装、名入れなど、注文のときにお客さまが選ぶか入力すること
ALTER TABLE products ADD COLUMN options jsonb NOT NULL DEFAULT '[]';

-- +goose Down
ALTER TABLE products DROP COLUMN options;
