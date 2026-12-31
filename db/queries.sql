-- 店舗が使う問い合わせは、必ず shop_id で絞る。

-- name: UpsertShop :exec
INSERT INTO shops (shop_id, status, revision) VALUES ($1, $2, $3)
ON CONFLICT (shop_id) DO UPDATE SET status = EXCLUDED.status, revision = EXCLUDED.revision
WHERE shops.revision < EXCLUDED.revision;

-- name: GetShopStatus :one
SELECT status FROM shops WHERE shop_id = $1;

-- name: InsertCategory :exec
INSERT INTO categories (id, name, parent_id)
VALUES (sqlc.arg(id), sqlc.arg(name), nullif(sqlc.arg(parent_id)::text, '')::uuid);

-- name: ListCategories :many
SELECT id, name, coalesce(parent_id::text, '')::text AS parent_id FROM categories ORDER BY parent_id NULLS FIRST, name;

-- name: InsertProduct :execrows
INSERT INTO products (id, shop_id, idempotency_key, status, name, description, category_id, image_urls, tax_category, options)
VALUES ($1, $2, $3, 'draft', $4, $5, $6, $7, $8, $9)
ON CONFLICT (shop_id, idempotency_key) DO NOTHING;

-- name: GetProductByKey :one
SELECT * FROM products WHERE shop_id = $1 AND idempotency_key = $2;

-- name: GetProduct :one
SELECT * FROM products WHERE shop_id = $1 AND id = $2;

-- name: LockProduct :one
SELECT * FROM products WHERE shop_id = $1 AND id = $2 FOR UPDATE;

-- name: UpdateProduct :one
UPDATE products SET
    status = $3, status_reason = $4, name = $5, description = $6, category_id = $7, image_urls = $8, tax_category = $9, options = $10,
    revision = revision + 1, updated_at = now()
WHERE shop_id = $1 AND id = $2
RETURNING *;

-- name: ListProducts :many
SELECT * FROM products
WHERE shop_id = sqlc.arg(shop_id) AND (sqlc.arg(status)::text = '' OR status = sqlc.arg(status)) AND id < sqlc.arg(before)
ORDER BY id DESC LIMIT sqlc.arg(max_rows);

-- name: ListProductsForReview :many
SELECT * FROM products WHERE status = 'in_review' AND id > sqlc.arg(after) ORDER BY id LIMIT sqlc.arg(max_rows);

-- name: SearchProducts :many
SELECT p.* FROM products p JOIN shops s ON s.shop_id = p.shop_id AND s.status = 'active'
WHERE p.status = 'published' AND p.id < sqlc.arg(before)
  AND (sqlc.arg(query)::text = '' OR strpos(lower(p.name), lower(sqlc.arg(query))) > 0)
  AND (sqlc.arg(category_id)::text = '' OR p.category_id::text = sqlc.arg(category_id))
  AND (sqlc.arg(shop_id)::text = '' OR p.shop_id = sqlc.arg(shop_id))
ORDER BY p.id DESC LIMIT sqlc.arg(max_rows);

-- name: GetPublicProduct :one
SELECT p.* FROM products p JOIN shops s ON s.shop_id = p.shop_id AND s.status = 'active'
WHERE p.status = 'published' AND p.id = $1;

-- name: InsertSku :exec
INSERT INTO skus (id, product_id, shop_id, code, name, price_yen, active, position) VALUES ($1, $2, $3, $4, $5, $6, true, $7);

-- name: DeactivateSkus :exec
UPDATE skus SET active = false WHERE shop_id = $1 AND product_id = $2;

-- name: UpdateSku :execrows
UPDATE skus SET code = $4, name = $5, price_yen = $6, active = true, position = $7
WHERE shop_id = $1 AND product_id = $2 AND id = $3;

-- name: ListSkus :many
SELECT * FROM skus WHERE product_id = ANY(sqlc.arg(product_ids)::uuid[]) ORDER BY active DESC, position, id;

-- name: ListOffers :many
SELECT k.id AS sku_id, k.product_id, k.shop_id, p.name AS product_name, k.name AS sku_name, k.price_yen, p.tax_category, p.options,
       coalesce(p.image_urls[1], '')::text AS image_url,
       (k.active AND p.status = 'published' AND coalesce(s.status, '') = 'active')::boolean AS purchasable
FROM skus k JOIN products p ON p.id = k.product_id LEFT JOIN shops s ON s.shop_id = k.shop_id
WHERE k.id = ANY(sqlc.arg(sku_ids)::uuid[]);

-- name: InsertFeature :execrows
INSERT INTO features (id, idempotency_key, title, lead, image_url, sections, starts_at, ends_at, priority)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
ON CONFLICT (idempotency_key) DO NOTHING;

-- name: GetFeatureByKey :one
SELECT * FROM features WHERE idempotency_key = $1;

-- name: GetFeature :one
SELECT * FROM features WHERE id = $1;

-- name: LockFeature :one
SELECT * FROM features WHERE id = $1 FOR UPDATE;

-- name: UpdateFeature :one
UPDATE features SET
    title = $2, lead = $3, image_url = $4, sections = $5, starts_at = $6, ends_at = $7, priority = $8, published_at = $9,
    revision = revision + 1, updated_at = now()
WHERE id = $1
RETURNING *;

-- name: DeleteFeature :exec
DELETE FROM features WHERE id = $1;

-- 状態の決め方は、features.go の stateOf と揃える。
-- name: ListFeatures :many
SELECT * FROM features
WHERE id < sqlc.arg(before) AND (sqlc.arg(state)::text = '' OR sqlc.arg(state) = CASE
    WHEN published_at IS NULL THEN 'draft'
    WHEN ends_at <= now() THEN 'ended'
    WHEN starts_at > now() THEN 'scheduled'
    ELSE 'running' END)
ORDER BY id DESC LIMIT sqlc.arg(max_rows);

-- name: ListRunningFeatures :many
SELECT * FROM features
WHERE published_at IS NOT NULL AND (starts_at IS NULL OR starts_at <= now()) AND (ends_at IS NULL OR ends_at > now())
ORDER BY priority DESC, coalesce(starts_at, published_at) DESC, id DESC LIMIT sqlc.arg(max_rows);

-- name: ListFeatureProducts :many
SELECT p.id, p.shop_id, p.name, coalesce(p.image_urls[1], '')::text AS image_url,
       (p.status = 'published' AND coalesce(s.status, '') = 'active')::boolean AS visible
FROM products p LEFT JOIN shops s ON s.shop_id = p.shop_id
WHERE p.id = ANY(sqlc.arg(product_ids)::uuid[]);

-- name: InsertImageTest :execrows
INSERT INTO image_tests (id, shop_id, product_id, idempotency_key, image_url_a, image_url_b, started_at, ends_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT DO NOTHING;

-- name: GetImageTestByKey :one
SELECT * FROM image_tests WHERE shop_id = $1 AND idempotency_key = $2;

-- name: GetImageTest :one
SELECT * FROM image_tests WHERE shop_id = $1 AND id = $2;

-- name: GetUnfinishedImageTest :one
SELECT * FROM image_tests WHERE shop_id = $1 AND product_id = $2 AND finished_at IS NULL;

-- name: CountUnfinishedImageTests :one
SELECT count(*) FROM image_tests WHERE shop_id = $1 AND finished_at IS NULL;

-- name: FinishImageTest :one
UPDATE image_tests SET finished_at = $3, adopted = $4 WHERE shop_id = $1 AND id = $2 RETURNING *;

-- name: ListImageTests :many
SELECT sqlc.embed(t), p.name AS product_name FROM image_tests t JOIN products p ON p.id = t.product_id
WHERE t.shop_id = sqlc.arg(shop_id) AND (sqlc.arg(product_id)::text = '' OR t.product_id::text = sqlc.arg(product_id))
  AND (NOT sqlc.arg(unfinished_only)::boolean OR t.finished_at IS NULL) AND t.id < sqlc.arg(before)
ORDER BY t.id DESC LIMIT sqlc.arg(max_rows);

-- name: ListRunningImageTests :many
SELECT sqlc.embed(t), p.name AS product_name FROM image_tests t JOIN products p ON p.id = t.product_id
JOIN shops s ON s.shop_id = t.shop_id AND s.status = 'active'
WHERE t.finished_at IS NULL AND t.ends_at > now() ORDER BY t.id;
