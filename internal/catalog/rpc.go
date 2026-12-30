package catalog

import (
	"context"
	"strings"
	"uuid"

	"connectrpc.com/connect"
	catalogv1 "github.com/tsutsumi389/nakamise-contracts/gen/go/nakamise/catalog/v1"
	"github.com/tsutsumi389/nakamise-service-kit/authn"

	"github.com/tsutsumi389/nakamise-catalog/internal/store"
)

// 運営の役割。
const (
	roleAdmin           = "admin"
	roleProductReviewer = "product_reviewer"
)

const (
	defaultPageSize = 50
	maxPageSize     = 100
	maxBatch        = 100
)

func (h *Handler) ListCategories(ctx context.Context, _ *connect.Request[catalogv1.ListCategoriesRequest]) (*connect.Response[catalogv1.ListCategoriesResponse], error) {
	rows, err := store.New(h.DB).ListCategories(ctx)
	if err != nil {
		return nil, err
	}
	res := &catalogv1.ListCategoriesResponse{}
	for _, c := range rows {
		res.Categories = append(res.Categories, &catalogv1.Category{Id: c.ID, Name: c.Name, ParentId: c.ParentID})
	}
	return connect.NewResponse(res), nil
}

func (h *Handler) CreateCategory(ctx context.Context, req *connect.Request[catalogv1.CreateCategoryRequest]) (*connect.Response[catalogv1.CreateCategoryResponse], error) {
	if err := authn.RequireStaffRole(ctx, roleProductReviewer, roleAdmin); err != nil {
		return nil, err
	}
	m := req.Msg
	if !lengthBetween(m.GetName(), 1, 100) || m.GetParentId() != "" && !isUUID(m.GetParentId()) {
		return nil, invalid("カテゴリの名前か親の指定が正しくありません")
	}
	id := uuid.NewV7().String()
	if err := store.New(h.DB).InsertCategory(ctx, store.InsertCategoryParams{ID: id, Name: m.GetName(), ParentID: m.GetParentId()}); err != nil {
		return nil, constraintError(err)
	}
	return connect.NewResponse(&catalogv1.CreateCategoryResponse{Category: &catalogv1.Category{Id: id, Name: m.GetName(), ParentId: m.GetParentId()}}), nil
}

func (h *Handler) SearchProducts(ctx context.Context, req *connect.Request[catalogv1.SearchProductsRequest]) (*connect.Response[catalogv1.SearchProductsResponse], error) {
	m := req.Msg
	if !lengthBetween(m.GetQuery(), 0, 100) {
		return nil, invalid("検索する言葉は100文字までです")
	}
	before, size, err := newestFirst(m.GetPageToken(), m.GetPageSize())
	if err != nil {
		return nil, err
	}
	rows, err := store.New(h.DB).SearchProducts(ctx, store.SearchProductsParams{
		Before: before, Query: m.GetQuery(), CategoryID: m.GetCategoryId(), ShopID: m.GetShopId(), MaxRows: size + 1,
	})
	if err != nil {
		return nil, err
	}
	rows, next := cut(rows, size)
	res := &catalogv1.SearchProductsResponse{NextPageToken: next}
	skus, err := h.skusOf(ctx, rows)
	if err != nil {
		return nil, err
	}
	for _, p := range rows {
		res.Products = append(res.Products, toPublic(p, skus[p.ID]))
	}
	return connect.NewResponse(res), nil
}

func (h *Handler) GetPublicProduct(ctx context.Context, req *connect.Request[catalogv1.GetPublicProductRequest]) (*connect.Response[catalogv1.GetPublicProductResponse], error) {
	if !isUUID(req.Msg.GetProductId()) {
		return nil, notFound()
	}
	q := store.New(h.DB)
	p, err := q.GetPublicProduct(ctx, req.Msg.GetProductId())
	if err != nil {
		return nil, orNotFound(err)
	}
	skus, err := q.ListSkus(ctx, []string{p.ID})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&catalogv1.GetPublicProductResponse{Product: toPublic(p, skus)}), nil
}

func (h *Handler) BatchGetSkus(ctx context.Context, req *connect.Request[catalogv1.BatchGetSkusRequest]) (*connect.Response[catalogv1.BatchGetSkusResponse], error) {
	ids := req.Msg.GetSkuIds()
	if len(ids) > maxBatch {
		return nil, invalid("一度に指定できるSKUは100件までです")
	}
	for _, id := range ids {
		if !isUUID(id) {
			return nil, invalid("SKUのIDが正しくありません")
		}
	}
	rows, err := store.New(h.DB).ListOffers(ctx, ids)
	if err != nil {
		return nil, err
	}
	res := &catalogv1.BatchGetSkusResponse{}
	for _, r := range rows {
		res.Offers = append(res.Offers, &catalogv1.SkuOffer{
			SkuId: r.SkuID, ProductId: r.ProductID, ShopId: r.ShopID, ProductName: r.ProductName, SkuName: r.SkuName,
			PriceYen: r.PriceYen, TaxCategory: keyOf(taxNames, r.TaxCategory), Purchasable: r.Purchasable, ImageUrl: r.ImageUrl,
			Options: toOptions(r.Options),
		})
	}
	return connect.NewResponse(res), nil
}

func (h *Handler) CreateProduct(ctx context.Context, req *connect.Request[catalogv1.CreateProductRequest]) (*connect.Response[catalogv1.CreateProductResponse], error) {
	m := req.Msg
	if err := authn.RequireSeller(ctx, m.GetShopId()); err != nil {
		return nil, err
	}
	if !lengthBetween(m.GetIdempotencyKey(), 1, 100) {
		return nil, invalid("idempotency_key は1から100文字です")
	}
	if err := validateContent(m.GetContent()); err != nil {
		return nil, err
	}
	if err := validateSkus(m.GetSkus()); err != nil {
		return nil, err
	}
	for _, s := range m.GetSkus() {
		if s.GetId() != "" {
			return nil, invalid("新しい商品のSKUにIDは指定できません")
		}
	}
	p, err := h.create(ctx, m)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&catalogv1.CreateProductResponse{Product: p}), nil
}

// UpdateProduct は、公開中の商品も公開したまま変える。問題があれば運営が販売を止める。
func (h *Handler) UpdateProduct(ctx context.Context, req *connect.Request[catalogv1.UpdateProductRequest]) (*connect.Response[catalogv1.UpdateProductResponse], error) {
	m, c := req.Msg, req.Msg.GetContent()
	if err := authn.RequireSeller(ctx, m.GetShopId()); err != nil {
		return nil, err
	}
	if err := validateContent(c); err != nil {
		return nil, err
	}
	if err := validateSkus(m.GetSkus()); err != nil {
		return nil, err
	}
	options, err := readOptions(c.GetOptions())
	if err != nil {
		return nil, err
	}
	p, err := h.update(ctx, m.GetShopId(), m.GetProductId(), "product.update", m.GetSkus(), func(_ context.Context, _ *store.Queries, p *store.Product) error {
		if p.Status == statusArchived || p.Status == statusStopped {
			return refused("販売終了か販売停止の商品は変更できません")
		}
		p.Name, p.Description, p.CategoryID = strings.TrimSpace(c.GetName()), c.GetDescription(), c.GetCategoryId()
		p.ImageUrls, p.TaxCategory, p.Options = images(c), taxNames[c.GetTaxCategory()], options
		return nil
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&catalogv1.UpdateProductResponse{Product: p}), nil
}

func (h *Handler) GetProduct(ctx context.Context, req *connect.Request[catalogv1.GetProductRequest]) (*connect.Response[catalogv1.GetProductResponse], error) {
	m := req.Msg
	if err := authn.RequireShop(ctx, m.GetShopId()); err != nil {
		return nil, err
	}
	if !isUUID(m.GetProductId()) {
		return nil, notFound()
	}
	q := store.New(h.DB)
	p, err := q.GetProduct(ctx, store.GetProductParams{ShopID: m.GetShopId(), ID: m.GetProductId()})
	if err != nil {
		return nil, orNotFound(err)
	}
	skus, err := q.ListSkus(ctx, []string{p.ID})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&catalogv1.GetProductResponse{Product: toProduct(p, skus)}), nil
}

func (h *Handler) ListProducts(ctx context.Context, req *connect.Request[catalogv1.ListProductsRequest]) (*connect.Response[catalogv1.ListProductsResponse], error) {
	m := req.Msg
	if err := authn.RequireShop(ctx, m.GetShopId()); err != nil {
		return nil, err
	}
	status, ok := statusNames[m.GetStatus()]
	if !ok {
		return nil, invalid("status が正しくありません")
	}
	before, size, err := newestFirst(m.GetPageToken(), m.GetPageSize())
	if err != nil {
		return nil, err
	}
	rows, err := store.New(h.DB).ListProducts(ctx, store.ListProductsParams{ShopID: m.GetShopId(), Status: status, Before: before, MaxRows: size + 1})
	if err != nil {
		return nil, err
	}
	rows, next := cut(rows, size)
	products, err := h.toProducts(ctx, rows)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&catalogv1.ListProductsResponse{Products: products, NextPageToken: next}), nil
}

func (h *Handler) ListProductsForReview(ctx context.Context, req *connect.Request[catalogv1.ListProductsForReviewRequest]) (*connect.Response[catalogv1.ListProductsForReviewResponse], error) {
	if err := authn.RequireStaffRole(ctx, roleProductReviewer, roleAdmin); err != nil {
		return nil, err
	}
	after, size, err := page(req.Msg.GetPageToken(), req.Msg.GetPageSize(), uuid.Nil().String())
	if err != nil {
		return nil, err
	}
	rows, err := store.New(h.DB).ListProductsForReview(ctx, store.ListProductsForReviewParams{After: after, MaxRows: size + 1})
	if err != nil {
		return nil, err
	}
	rows, next := cut(rows, size)
	products, err := h.toProducts(ctx, rows)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&catalogv1.ListProductsForReviewResponse{Products: products, NextPageToken: next}), nil
}

func (h *Handler) SubmitProduct(ctx context.Context, req *connect.Request[catalogv1.SubmitProductRequest]) (*connect.Response[catalogv1.SubmitProductResponse], error) {
	if err := authn.RequireSeller(ctx, req.Msg.GetShopId()); err != nil {
		return nil, err
	}
	p, err := h.update(ctx, req.Msg.GetShopId(), req.Msg.GetProductId(), "product.submit", nil, func(ctx context.Context, q *store.Queries, p *store.Product) error {
		status, err := q.GetShopStatus(ctx, p.ShopID)
		if err != nil {
			return err
		}
		if status != "active" {
			return refused("営業中の店舗だけが審査に出せます")
		}
		return transition(p, statusInReview, "", statusDraft)
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&catalogv1.SubmitProductResponse{Product: p}), nil
}

func (h *Handler) UnpublishProduct(ctx context.Context, req *connect.Request[catalogv1.UnpublishProductRequest]) (*connect.Response[catalogv1.UnpublishProductResponse], error) {
	if err := authn.RequireSeller(ctx, req.Msg.GetShopId()); err != nil {
		return nil, err
	}
	p, err := h.update(ctx, req.Msg.GetShopId(), req.Msg.GetProductId(), "product.unpublish", nil, to(statusDraft, "", statusInReview, statusPublished))
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&catalogv1.UnpublishProductResponse{Product: p}), nil
}

func (h *Handler) ArchiveProduct(ctx context.Context, req *connect.Request[catalogv1.ArchiveProductRequest]) (*connect.Response[catalogv1.ArchiveProductResponse], error) {
	if err := authn.RequireSeller(ctx, req.Msg.GetShopId()); err != nil {
		return nil, err
	}
	p, err := h.update(ctx, req.Msg.GetShopId(), req.Msg.GetProductId(), "product.archive", nil, to(statusArchived, "", statusDraft, statusInReview, statusPublished))
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&catalogv1.ArchiveProductResponse{Product: p}), nil
}

func (h *Handler) ApproveProduct(ctx context.Context, req *connect.Request[catalogv1.ApproveProductRequest]) (*connect.Response[catalogv1.ApproveProductResponse], error) {
	if err := authn.RequireStaffRole(ctx, roleProductReviewer, roleAdmin); err != nil {
		return nil, err
	}
	p, err := h.update(ctx, req.Msg.GetShopId(), req.Msg.GetProductId(), "product.approve", nil, to(statusPublished, "", statusInReview))
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&catalogv1.ApproveProductResponse{Product: p}), nil
}

func (h *Handler) RejectProduct(ctx context.Context, req *connect.Request[catalogv1.RejectProductRequest]) (*connect.Response[catalogv1.RejectProductResponse], error) {
	if err := authn.RequireStaffRole(ctx, roleProductReviewer, roleAdmin); err != nil {
		return nil, err
	}
	if !lengthBetween(req.Msg.GetReason(), 1, 500) {
		return nil, invalid("理由は1から500文字です")
	}
	p, err := h.update(ctx, req.Msg.GetShopId(), req.Msg.GetProductId(), "product.reject", nil, to(statusDraft, req.Msg.GetReason(), statusInReview))
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&catalogv1.RejectProductResponse{Product: p}), nil
}

func (h *Handler) StopProduct(ctx context.Context, req *connect.Request[catalogv1.StopProductRequest]) (*connect.Response[catalogv1.StopProductResponse], error) {
	if err := authn.RequireStaffRole(ctx, roleProductReviewer, roleAdmin); err != nil {
		return nil, err
	}
	if !lengthBetween(req.Msg.GetReason(), 1, 500) {
		return nil, invalid("理由は1から500文字です")
	}
	p, err := h.update(ctx, req.Msg.GetShopId(), req.Msg.GetProductId(), "product.stop", nil, to(statusStopped, req.Msg.GetReason(), statusPublished, statusInReview, statusDraft))
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&catalogv1.StopProductResponse{Product: p}), nil
}

func (h *Handler) ReleaseProduct(ctx context.Context, req *connect.Request[catalogv1.ReleaseProductRequest]) (*connect.Response[catalogv1.ReleaseProductResponse], error) {
	if err := authn.RequireStaffRole(ctx, roleProductReviewer, roleAdmin); err != nil {
		return nil, err
	}
	p, err := h.update(ctx, req.Msg.GetShopId(), req.Msg.GetProductId(), "product.release", nil, to(statusDraft, "", statusStopped))
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&catalogv1.ReleaseProductResponse{Product: p}), nil
}

// to は、状態だけを変える操作を作る。
func to(status, reason string, from ...string) func(context.Context, *store.Queries, *store.Product) error {
	return func(_ context.Context, _ *store.Queries, p *store.Product) error {
		return transition(p, status, reason, from...)
	}
}

func (h *Handler) skusOf(ctx context.Context, products []store.Product) (map[string][]store.Sku, error) {
	ids := make([]string, len(products))
	for i, p := range products {
		ids[i] = p.ID
	}
	rows, err := store.New(h.DB).ListSkus(ctx, ids)
	if err != nil {
		return nil, err
	}
	res := map[string][]store.Sku{}
	for _, s := range rows {
		res[s.ProductID] = append(res[s.ProductID], s)
	}
	return res, nil
}

func (h *Handler) toProducts(ctx context.Context, rows []store.Product) ([]*catalogv1.Product, error) {
	skus, err := h.skusOf(ctx, rows)
	if err != nil {
		return nil, err
	}
	res := make([]*catalogv1.Product, len(rows))
	for i, p := range rows {
		res[i] = toProduct(p, skus[p.ID])
	}
	return res, nil
}

// page は、続きの位置と件数を確かめる。最初のページでは first から始める。
func page(token string, size int32, first string) (string, int32, error) {
	if token == "" {
		token = first
	} else if !isUUID(token) {
		return "", 0, invalid("page_token が正しくありません")
	}
	if size <= 0 {
		size = defaultPageSize
	}
	return token, min(size, maxPageSize), nil
}

func newestFirst(token string, size int32) (string, int32, error) {
	return page(token, size, uuid.Max().String())
}

// cut は、1件多く読んだ結果を size 件に縮め、続きがあればその位置を返す。
func cut(rows []store.Product, size int32) ([]store.Product, string) {
	if len(rows) <= int(size) {
		return rows, ""
	}
	return rows[:size], rows[size-1].ID
}
