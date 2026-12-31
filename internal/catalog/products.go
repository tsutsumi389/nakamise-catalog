package catalog

import (
	"context"
	"errors"
	"strings"
	"time"
	"uuid"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	catalogv1 "github.com/tsutsumi389/nakamise-contracts/gen/go/nakamise/catalog/v1"
	"github.com/tsutsumi389/nakamise-service-kit/audit"
	"github.com/tsutsumi389/nakamise-service-kit/event"
	"github.com/tsutsumi389/nakamise-service-kit/postgres"

	"github.com/tsutsumi389/nakamise-catalog/internal/store"
)

// Handler は CatalogService の実装。
type Handler struct {
	DB     *pgxpool.Pool
	Outbox *event.Outbox
}

func (h *Handler) create(ctx context.Context, m *catalogv1.CreateProductRequest) (*catalogv1.Product, error) {
	c := m.GetContent()
	options, err := readOptions(c.GetOptions())
	if err != nil {
		return nil, err
	}
	var res *catalogv1.Product
	err = postgres.InTx(ctx, h.DB, func(tx pgx.Tx) error {
		q := store.New(tx)
		status, err := q.GetShopStatus(ctx, m.GetShopId())
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if status == "" || status == "closed" {
			return refused("承認済みで、退店していない店舗だけが商品を登録できます")
		}
		n, err := q.InsertProduct(ctx, store.InsertProductParams{
			ID: uuid.NewV7().String(), ShopID: m.GetShopId(), IdempotencyKey: m.GetIdempotencyKey(),
			Name: strings.TrimSpace(c.GetName()), Description: c.GetDescription(), CategoryID: c.GetCategoryId(),
			ImageUrls: images(c), TaxCategory: taxNames[c.GetTaxCategory()], Options: options,
		})
		if err != nil {
			return err
		}
		p, err := q.GetProductByKey(ctx, store.GetProductByKeyParams{ShopID: m.GetShopId(), IdempotencyKey: m.GetIdempotencyKey()})
		if err != nil {
			return err
		}
		if n == 0 { // 送り直し
			skus, err := q.ListSkus(ctx, []string{p.ID})
			res = toProduct(p, skus)
			return err
		}
		if err := saveSkus(ctx, q, p, m.GetSkus()); err != nil {
			return err
		}
		res, err = h.record(ctx, tx, p, "product.create", "")
		return err
	})
	return res, constraintError(err)
}

// update は商品を占有して change を適用し、イベントと操作の記録を同じトランザクションで残す。
// skus が nil なら、SKUは変えない。
func (h *Handler) update(ctx context.Context, shopID, productID, action string, skus []*catalogv1.SkuInput, change func(context.Context, *store.Queries, *store.Product) error) (*catalogv1.Product, error) {
	if !isUUID(productID) {
		return nil, notFound()
	}
	var res *catalogv1.Product
	err := postgres.InTx(ctx, h.DB, func(tx pgx.Tx) error {
		q := store.New(tx)
		p, err := q.LockProduct(ctx, store.LockProductParams{ShopID: shopID, ID: productID})
		if err != nil {
			return orNotFound(err)
		}
		before := p.Status
		if err := change(ctx, q, &p); err != nil {
			return err
		}
		if skus != nil {
			if err := q.DeactivateSkus(ctx, store.DeactivateSkusParams{ShopID: shopID, ProductID: productID}); err != nil {
				return err
			}
			if err := saveSkus(ctx, q, p, skus); err != nil {
				return err
			}
		}
		p, err = q.UpdateProduct(ctx, updateParams(p))
		if err != nil {
			return err
		}
		if err := h.endImageTest(ctx, tx, p); err != nil {
			return err
		}
		res, err = h.record(ctx, tx, p, action, before)
		return err
	})
	return res, constraintError(err)
}

func updateParams(p store.Product) store.UpdateProductParams {
	return store.UpdateProductParams{
		ShopID: p.ShopID, ID: p.ID, Status: p.Status, StatusReason: p.StatusReason, Name: p.Name, Description: p.Description,
		CategoryID: p.CategoryID, ImageUrls: p.ImageUrls, TaxCategory: p.TaxCategory, Options: p.Options,
	}
}

// saveSkus は、IDのあるSKUを更新し、ないSKUを新しく作る。
func saveSkus(ctx context.Context, q *store.Queries, p store.Product, skus []*catalogv1.SkuInput) error {
	for i, s := range skus {
		if s.GetId() == "" {
			if err := q.InsertSku(ctx, store.InsertSkuParams{
				ID: uuid.NewV7().String(), ProductID: p.ID, ShopID: p.ShopID, Code: s.GetCode(), Name: s.GetName(),
				PriceYen: s.GetPriceYen(), Position: int32(i),
			}); err != nil {
				return err
			}
			continue
		}
		n, err := q.UpdateSku(ctx, store.UpdateSkuParams{
			ShopID: p.ShopID, ProductID: p.ID, ID: s.GetId(), Code: s.GetCode(), Name: s.GetName(),
			PriceYen: s.GetPriceYen(), Position: int32(i),
		})
		if err != nil {
			return err
		}
		if n == 0 {
			return invalid("この商品にないSKUが指定されています")
		}
	}
	return nil
}

func (h *Handler) record(ctx context.Context, tx pgx.Tx, p store.Product, action, before string) (*catalogv1.Product, error) {
	skus, err := store.New(tx).ListSkus(ctx, []string{p.ID})
	if err != nil {
		return nil, err
	}
	res := toProduct(p, skus)
	if err := h.Outbox.Add(ctx, tx, p.ShopID, time.Now(), &catalogv1.ProductChanged{
		ProductId: p.ID, Revision: p.Revision, Status: res.GetStatus(), Content: res.GetContent(), Skus: res.GetSkus(),
	}); err != nil {
		return nil, err
	}
	prices := map[string]int64{}
	for _, s := range skus {
		if s.Active {
			prices[s.Code] = s.PriceYen
		}
	}
	return res, audit.Record(ctx, tx, audit.Entry{ShopID: p.ShopID, Action: action, Target: p.ID, Detail: map[string]any{
		"status_before": before, "status_after": p.Status, "reason": p.StatusReason, "name": p.Name, "prices": prices,
	}})
}

func images(c *catalogv1.ProductContent) []string {
	if c.GetImageUrls() == nil {
		return []string{}
	}
	return c.GetImageUrls()
}

func orNotFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return notFound()
	}
	return err
}

// constraintError は、DBの制約に反したときのエラーを、利用者に分かる形に変える。
func constraintError(err error) error {
	pe, ok := errors.AsType[*pgconn.PgError](err)
	if !ok {
		return err
	}
	switch pe.ConstraintName {
	case "skus_code":
		return connect.NewError(connect.CodeAlreadyExists, errors.New("SKUの番号が、店舗の別のSKUと重複しています"))
	case "products_category_id_fkey":
		return invalid("カテゴリが見つかりません")
	case "categories_parent_id_fkey":
		return invalid("親のカテゴリが見つかりません")
	case "categories_parent_id_name_key":
		return connect.NewError(connect.CodeAlreadyExists, errors.New("同じ名前のカテゴリがあります"))
	}
	return err
}
