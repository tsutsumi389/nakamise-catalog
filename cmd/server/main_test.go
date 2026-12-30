package main

import (
	"net/http"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5"
	catalogv1 "github.com/tsutsumi389/nakamise-contracts/gen/go/nakamise/catalog/v1"
	"github.com/tsutsumi389/nakamise-contracts/gen/go/nakamise/catalog/v1/catalogv1connect"
	sellerv1 "github.com/tsutsumi389/nakamise-contracts/gen/go/nakamise/seller/v1"
	"github.com/tsutsumi389/nakamise-service-kit/app"
	"github.com/tsutsumi389/nakamise-service-kit/authn"
	"github.com/tsutsumi389/nakamise-service-kit/event"
	"github.com/tsutsumi389/nakamise-service-kit/postgres"
	"github.com/tsutsumi389/nakamise-service-kit/testkit"
	"google.golang.org/protobuf/proto"

	"github.com/tsutsumi389/nakamise-catalog/db"
)

type env struct {
	t        *testing.T
	app      *app.App
	url      string
	category string
}

func (e *env) as(p authn.Principal) catalogv1connect.CatalogServiceClient {
	return catalogv1connect.NewCatalogServiceClient(http.DefaultClient, e.url, testkit.As(p))
}

func (e *env) seller(shop string) catalogv1connect.CatalogServiceClient {
	return e.as(authn.Principal{Subject: "seller-" + shop, Kind: authn.KindSeller, ShopIDs: []string{shop}})
}

func (e *env) staff() catalogv1connect.CatalogServiceClient {
	return e.as(authn.Principal{Subject: "staff", Kind: authn.KindStaff, Roles: []string{"product_reviewer"}})
}

func (e *env) member() catalogv1connect.CatalogServiceClient {
	return e.as(authn.Principal{Subject: "m", Kind: authn.KindMember})
}

// shopEvent は seller の代わりにイベントを出し、反映を待つ。
func (e *env) shopEvent(shop, wantStatus string, m proto.Message) {
	e.t.Helper()
	ctx := e.t.Context()
	if err := postgres.InTx(ctx, e.app.DB, func(tx pgx.Tx) error {
		return event.NewOutbox("seller").Add(ctx, tx, shop, time.Now(), m)
	}); err != nil {
		e.t.Fatal(err)
	}
	testkit.Eventually(e.t, shop+" が "+wantStatus, func() bool {
		var s string
		return e.app.DB.QueryRow(ctx, `SELECT status FROM shops WHERE shop_id = $1`, shop).Scan(&s) == nil && s == wantStatus
	})
}

func start(t *testing.T) *env {
	a, url := testkit.Serve(t, db.Migrations(), setup)
	e := &env{t: t, app: a, url: url}
	res, err := e.staff().CreateCategory(t.Context(), connect.NewRequest(&catalogv1.CreateCategoryRequest{Name: "食器"}))
	if err != nil {
		t.Fatal(err)
	}
	e.category = res.Msg.GetCategory().GetId()
	e.shopEvent("a", "active", &sellerv1.ShopApproved{Revision: 1})
	e.shopEvent("b", "active", &sellerv1.ShopApproved{Revision: 1})
	return e
}

func (e *env) content(name string) *catalogv1.ProductContent {
	return &catalogv1.ProductContent{Name: name, CategoryId: e.category, ImageUrls: []string{"https://img.example.com/1.jpg"}, TaxCategory: catalogv1.TaxCategory_TAX_CATEGORY_STANDARD}
}

func (e *env) create(shop, name, code string) *catalogv1.Product {
	e.t.Helper()
	res, err := e.seller(shop).CreateProduct(e.t.Context(), connect.NewRequest(&catalogv1.CreateProductRequest{
		ShopId: shop, Content: e.content(name), Skus: []*catalogv1.SkuInput{{Code: code, Name: "白", PriceYen: 1200}}, IdempotencyKey: code,
	}))
	if err != nil {
		e.t.Fatal(err)
	}
	return res.Msg.GetProduct()
}

func (e *env) publish(p *catalogv1.Product) {
	e.t.Helper()
	ctx := e.t.Context()
	if _, err := e.seller(p.GetShopId()).SubmitProduct(ctx, connect.NewRequest(&catalogv1.SubmitProductRequest{ShopId: p.GetShopId(), ProductId: p.GetId()})); err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.staff().ApproveProduct(ctx, connect.NewRequest(&catalogv1.ApproveProductRequest{ShopId: p.GetShopId(), ProductId: p.GetId()})); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) search(m *catalogv1.SearchProductsRequest) *catalogv1.SearchProductsResponse {
	e.t.Helper()
	res, err := e.member().SearchProducts(e.t.Context(), connect.NewRequest(m))
	if err != nil {
		e.t.Fatal(err)
	}
	return res.Msg
}

func (e *env) purchasable(sku string) bool {
	e.t.Helper()
	res, err := e.as(authn.Principal{Subject: "order", Kind: authn.KindService}).BatchGetSkus(e.t.Context(), connect.NewRequest(&catalogv1.BatchGetSkusRequest{SkuIds: []string{sku}}))
	if err != nil || len(res.Msg.GetOffers()) != 1 {
		e.t.Fatalf("got %v %v", res, err)
	}
	if o := res.Msg.GetOffers()[0]; o.GetImageUrl() != "https://img.example.com/1.jpg" {
		e.t.Fatalf("画像が違います: %v", o)
	}
	return res.Msg.GetOffers()[0].GetPurchasable()
}

func wantCode(t *testing.T, what string, err error, want connect.Code) {
	t.Helper()
	if err == nil || connect.CodeOf(err) != want {
		t.Fatalf("%s: got %v, want %v", what, err, want)
	}
}

func TestPublishFlow(t *testing.T) {
	e := start(t)
	ctx := t.Context()
	p := e.create("a", "白い茶碗", "C1")
	sku := p.GetSkus()[0].GetId()
	if again := e.create("a", "白い茶碗", "C1"); again.GetId() != p.GetId() || len(again.GetSkus()) != 1 {
		t.Fatalf("送り直しの結果が違います: %v", again)
	}
	if e.purchasable(sku) || len(e.search(&catalogv1.SearchProductsRequest{}).GetProducts()) != 0 {
		t.Fatal("下書きが買える状態です")
	}
	_, err := e.staff().ApproveProduct(ctx, connect.NewRequest(&catalogv1.ApproveProductRequest{ShopId: "a", ProductId: p.GetId()}))
	wantCode(t, "審査に出す前の承認", err, connect.CodeFailedPrecondition)
	_, err = e.seller("a").ApproveProduct(ctx, connect.NewRequest(&catalogv1.ApproveProductRequest{ShopId: "a", ProductId: p.GetId()}))
	wantCode(t, "出店者による承認", err, connect.CodePermissionDenied)

	e.publish(p)
	if !e.purchasable(sku) {
		t.Fatal("公開したのに買えません")
	}
	for query, want := range map[string]int{"茶碗": 1, "湯呑": 0, "%": 0, "": 1} {
		if got := len(e.search(&catalogv1.SearchProductsRequest{Query: query}).GetProducts()); got != want {
			t.Errorf("検索 %q: got %d, want %d", query, got, want)
		}
	}

	stop := &catalogv1.StopProductRequest{ShopId: "a", ProductId: p.GetId(), Reason: "安全性の確認"}
	if _, err := e.staff().StopProduct(ctx, connect.NewRequest(stop)); err != nil {
		t.Fatal(err)
	}
	if e.purchasable(sku) {
		t.Fatal("販売停止なのに買えます")
	}
	_, err = e.member().GetPublicProduct(ctx, connect.NewRequest(&catalogv1.GetPublicProductRequest{ProductId: p.GetId()}))
	wantCode(t, "販売停止の商品ページ", err, connect.CodeNotFound)
	_, err = e.seller("a").SubmitProduct(ctx, connect.NewRequest(&catalogv1.SubmitProductRequest{ShopId: "a", ProductId: p.GetId()}))
	wantCode(t, "販売停止の商品を店舗が再公開", err, connect.CodeFailedPrecondition)
	_, err = e.seller("a").ArchiveProduct(ctx, connect.NewRequest(&catalogv1.ArchiveProductRequest{ShopId: "a", ProductId: p.GetId()}))
	wantCode(t, "販売停止の商品を店舗が終了", err, connect.CodeFailedPrecondition)
	if _, err := e.staff().ReleaseProduct(ctx, connect.NewRequest(&catalogv1.ReleaseProductRequest{ShopId: "a", ProductId: p.GetId()})); err != nil {
		t.Fatal(err)
	}
}

func TestShopStatusControlsSales(t *testing.T) {
	e := start(t)
	p := e.create("a", "茶碗", "C1")
	e.publish(p)
	sku := p.GetSkus()[0].GetId()

	e.shopEvent("a", "suspended", &sellerv1.ShopSuspended{Revision: 5})
	if e.purchasable(sku) || len(e.search(&catalogv1.SearchProductsRequest{}).GetProducts()) != 0 {
		t.Fatal("休止中の店舗の商品が買えます")
	}
	// 遅れて届いた古いイベントでは、営業中に戻らない。
	e.shopEvent("a", "suspended", &sellerv1.ShopResumed{Revision: 3})
	testkit.Eventually(t, "古いイベントの処理", func() bool {
		var n int
		return e.app.DB.QueryRow(t.Context(), `SELECT count(*) FROM kit.inbox`).Scan(&n) == nil && n == 4
	})
	if e.purchasable(sku) {
		t.Fatal("古いイベントで営業中に戻りました")
	}
	e.shopEvent("a", "active", &sellerv1.ShopResumed{Revision: 6})
	if !e.purchasable(sku) {
		t.Fatal("再開したのに買えません")
	}
	e.shopEvent("a", "closed", &sellerv1.ShopClosed{Revision: 7})
	_, err := e.seller("a").CreateProduct(t.Context(), connect.NewRequest(&catalogv1.CreateProductRequest{ShopId: "a", Content: e.content("x"), Skus: []*catalogv1.SkuInput{{Code: "x", PriceYen: 1}}, IdempotencyKey: "x"}))
	wantCode(t, "退店後の登録", err, connect.CodeFailedPrecondition)
}

func TestUpdateSkus(t *testing.T) {
	e := start(t)
	p := e.create("a", "茶碗", "C1")
	e.create("a", "皿", "D1")
	first := p.GetSkus()[0].GetId()
	update := func(skus ...*catalogv1.SkuInput) (*catalogv1.Product, error) {
		res, err := e.seller("a").UpdateProduct(t.Context(), connect.NewRequest(&catalogv1.UpdateProductRequest{ShopId: "a", ProductId: p.GetId(), Content: e.content("茶碗 改"), Skus: skus}))
		if err != nil {
			return nil, err
		}
		return res.Msg.GetProduct(), nil
	}
	got, err := update(&catalogv1.SkuInput{Id: first, Code: "C1", PriceYen: 1500}, &catalogv1.SkuInput{Code: "C2", PriceYen: 2000})
	if err != nil || len(got.GetSkus()) != 2 || got.GetSkus()[0].GetPriceYen() != 1500 || got.GetContent().GetName() != "茶碗 改" {
		t.Fatalf("got %v %v", got, err)
	}
	second := got.GetSkus()[1].GetId()
	// 番号の入れ替え。
	if got, err = update(&catalogv1.SkuInput{Id: first, Code: "C2", PriceYen: 1}, &catalogv1.SkuInput{Id: second, Code: "C1", PriceYen: 1}); err != nil {
		t.Fatal(err)
	}
	// 指定しなかったSKUは残るが、販売を終える。
	if got, err = update(&catalogv1.SkuInput{Id: second, Code: "C1", PriceYen: 1}); err != nil || len(got.GetSkus()) != 2 || got.GetSkus()[1].GetId() != first || got.GetSkus()[1].GetActive() {
		t.Fatalf("got %v %v", got, err)
	}
	_, err = update(&catalogv1.SkuInput{Id: second, Code: "D1", PriceYen: 1})
	wantCode(t, "別の商品と同じ番号", err, connect.CodeAlreadyExists)
	_, err = update(&catalogv1.SkuInput{Id: e.create("b", "他店", "C1").GetSkus()[0].GetId(), Code: "Z", PriceYen: 1})
	wantCode(t, "他店舗のSKU", err, connect.CodeInvalidArgument)
	_, err = update(&catalogv1.SkuInput{Id: second, Code: "C1", PriceYen: 0})
	wantCode(t, "0円", err, connect.CodeInvalidArgument)
}

func TestOtherShopIsDenied(t *testing.T) {
	e := start(t)
	ctx, p, b := t.Context(), e.create("a", "茶碗", "C1"), e.seller("b")
	for shop, want := range map[string]connect.Code{"a": connect.CodePermissionDenied, "b": connect.CodeNotFound} {
		_, err := b.GetProduct(ctx, connect.NewRequest(&catalogv1.GetProductRequest{ShopId: shop, ProductId: p.GetId()}))
		wantCode(t, "取得", err, want)
		_, err = b.UpdateProduct(ctx, connect.NewRequest(&catalogv1.UpdateProductRequest{ShopId: shop, ProductId: p.GetId(), Content: e.content("x"), Skus: []*catalogv1.SkuInput{{Code: "x", PriceYen: 1}}}))
		wantCode(t, "変更", err, want)
		_, err = b.ArchiveProduct(ctx, connect.NewRequest(&catalogv1.ArchiveProductRequest{ShopId: shop, ProductId: p.GetId()}))
		wantCode(t, "販売終了", err, want)
	}
	_, err := b.ListProducts(ctx, connect.NewRequest(&catalogv1.ListProductsRequest{ShopId: "a"}))
	wantCode(t, "一覧", err, connect.CodePermissionDenied)
	_, err = e.staff().UpdateProduct(ctx, connect.NewRequest(&catalogv1.UpdateProductRequest{ShopId: "a", ProductId: p.GetId()}))
	wantCode(t, "運営による内容の変更", err, connect.CodePermissionDenied)
}

func TestSearchPagesAndCategories(t *testing.T) {
	e := start(t)
	for _, code := range []string{"1", "2", "3"} {
		e.publish(e.create("a", "皿"+code, code))
	}
	e.publish(e.create("b", "皿4", "4"))
	seen, token := map[string]bool{}, ""
	for {
		res := e.search(&catalogv1.SearchProductsRequest{Query: "皿", ShopId: "a", CategoryId: e.category, PageSize: 2, PageToken: token})
		for _, p := range res.GetProducts() {
			seen[p.GetId()] = true
		}
		if token = res.GetNextPageToken(); token == "" {
			break
		}
	}
	if len(seen) != 3 {
		t.Fatalf("got %d件", len(seen))
	}
	_, err := e.staff().CreateCategory(t.Context(), connect.NewRequest(&catalogv1.CreateCategoryRequest{Name: "食器"}))
	wantCode(t, "同名のカテゴリ", err, connect.CodeAlreadyExists)
	_, err = e.seller("a").CreateCategory(t.Context(), connect.NewRequest(&catalogv1.CreateCategoryRequest{Name: "x"}))
	wantCode(t, "出店者によるカテゴリ作成", err, connect.CodePermissionDenied)
	_, err = e.member().ListProductsForReview(t.Context(), connect.NewRequest(&catalogv1.ListProductsForReviewRequest{}))
	wantCode(t, "会員による審査一覧", err, connect.CodePermissionDenied)
}

func TestOptions(t *testing.T) {
	e := start(t)
	c := e.content("名入れの茶碗")
	c.Options = []*catalogv1.ProductOption{
		{Name: "のし", Kind: catalogv1.OptionKind_OPTION_KIND_CHOICE, Choices: []*catalogv1.OptionChoice{{Name: "お祝い"}, {Name: "内祝い", ExtraYen: 100}}},
		{Name: "名入れ", Kind: catalogv1.OptionKind_OPTION_KIND_TEXT, Required: true, MaxLength: 8, ExtraYen: 500, Note: "ひらがなか漢字"},
	}
	skus := []*catalogv1.SkuInput{{Code: "N1", Name: "白", PriceYen: 1200}}
	res, err := e.seller("a").CreateProduct(t.Context(), connect.NewRequest(&catalogv1.CreateProductRequest{ShopId: "a", Content: c, Skus: skus, IdempotencyKey: "n"}))
	if err != nil {
		t.Fatal(err)
	}
	p := res.Msg.GetProduct()
	e.publish(p)
	offers, err := e.as(authn.Principal{Subject: "order", Kind: authn.KindService}).BatchGetSkus(t.Context(), connect.NewRequest(&catalogv1.BatchGetSkusRequest{SkuIds: []string{p.GetSkus()[0].GetId()}}))
	if err != nil {
		t.Fatal(err)
	}
	for what, got := range map[string][]*catalogv1.ProductOption{"商品": p.GetContent().GetOptions(), "注文に使う内容": offers.Msg.GetOffers()[0].GetOptions()} {
		if !proto.Equal(&catalogv1.ProductContent{Options: got}, &catalogv1.ProductContent{Options: c.GetOptions()}) {
			t.Errorf("%sの選択肢が違います: %v", what, got)
		}
	}

	for what, o := range map[string]*catalogv1.ProductOption{
		"種類がない":    {Name: "箱"},
		"選べるものがない": {Name: "箱", Kind: catalogv1.OptionKind_OPTION_KIND_CHOICE},
		"文字数がない":   {Name: "箱", Kind: catalogv1.OptionKind_OPTION_KIND_TEXT},
		"料金が負":     {Name: "箱", Kind: catalogv1.OptionKind_OPTION_KIND_TEXT, MaxLength: 1, ExtraYen: -1},
		"名前が重なる":   {Name: "のし ", Kind: catalogv1.OptionKind_OPTION_KIND_TEXT, MaxLength: 1},
	} {
		wrong := proto.CloneOf(c)
		wrong.Options = append(wrong.Options, o)
		_, err := e.seller("a").UpdateProduct(t.Context(), connect.NewRequest(&catalogv1.UpdateProductRequest{ShopId: "a", ProductId: p.GetId(), Content: wrong, Skus: skus}))
		wantCode(t, what, err, connect.CodeInvalidArgument)
	}
}
