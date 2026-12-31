package main

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"connectrpc.com/connect"
	catalogv1 "github.com/tsutsumi389/nakamise-contracts/gen/go/nakamise/catalog/v1"
	"github.com/tsutsumi389/nakamise-contracts/gen/go/nakamise/catalog/v1/catalogv1connect"
	sellerv1 "github.com/tsutsumi389/nakamise-contracts/gen/go/nakamise/seller/v1"
	"github.com/tsutsumi389/nakamise-service-kit/authn"
	"github.com/tsutsumi389/nakamise-service-kit/testkit"
)

const (
	photo1 = "https://img.example.com/1.jpg" // content が付ける1枚目
	photo2 = "https://img.example.com/2.jpg"

	imageA = catalogv1.ImageVariant_IMAGE_VARIANT_A
	imageB = catalogv1.ImageVariant_IMAGE_VARIANT_B

	testRunning  = catalogv1.ImageTestState_IMAGE_TEST_STATE_RUNNING
	testAwaiting = catalogv1.ImageTestState_IMAGE_TEST_STATE_AWAITING_DECISION
	testFinished = catalogv1.ImageTestState_IMAGE_TEST_STATE_FINISHED
)

type imageTests struct {
	*env
	catalogv1connect.ImageTestServiceClient
	keys int
}

func (e *imageTests) start(p *catalogv1.Product, change func(*catalogv1.StartImageTestRequest)) (*catalogv1.ImageTest, error) {
	e.keys++
	req := &catalogv1.StartImageTestRequest{ShopId: p.GetShopId(), ProductId: p.GetId(), ImageUrl: photo2, IdempotencyKey: fmt.Sprint("k", e.keys)}
	if change != nil {
		change(req)
	}
	res, err := e.StartImageTest(e.t.Context(), connect.NewRequest(req))
	if err != nil {
		return nil, err
	}
	return res.Msg.GetTest(), nil
}

func (e *imageTests) finish(shop, id string, v catalogv1.ImageVariant) (*catalogv1.ImageTest, error) {
	res, err := e.FinishImageTest(e.t.Context(), connect.NewRequest(&catalogv1.FinishImageTestRequest{ShopId: shop, TestId: id, Adopt: v}))
	if err != nil {
		return nil, err
	}
	return res.Msg.GetTest(), nil
}

func (e *imageTests) list(m *catalogv1.ListImageTestsRequest) []*catalogv1.ImageTest {
	e.t.Helper()
	m.ShopId = "a"
	res, err := e.ListImageTests(e.t.Context(), connect.NewRequest(m))
	if err != nil {
		e.t.Fatal(err)
	}
	return res.Msg.GetTests()
}

func (e *imageTests) running() int {
	e.t.Helper()
	guest := catalogv1connect.NewImageTestServiceClient(http.DefaultClient, e.url, testkit.As(authn.Principal{Subject: "g", Kind: authn.KindGuest}))
	res, err := guest.ListRunningImageTests(e.t.Context(), connect.NewRequest(&catalogv1.ListRunningImageTestsRequest{}))
	if err != nil {
		e.t.Fatal(err)
	}
	return len(res.Msg.GetTests())
}

func (e *imageTests) images(p *catalogv1.Product) []string {
	e.t.Helper()
	res, err := e.seller("a").GetProduct(e.t.Context(), connect.NewRequest(&catalogv1.GetProductRequest{ShopId: "a", ProductId: p.GetId()}))
	if err != nil {
		e.t.Fatal(err)
	}
	return res.Msg.GetProduct().GetContent().GetImageUrls()
}

// update は、写真だけを変える。
func (e *imageTests) update(p *catalogv1.Product, urls ...string) {
	e.t.Helper()
	c := e.content(p.GetContent().GetName())
	c.ImageUrls = urls
	if _, err := e.seller("a").UpdateProduct(e.t.Context(), connect.NewRequest(&catalogv1.UpdateProductRequest{
		ShopId: "a", ProductId: p.GetId(), Content: c, Skus: []*catalogv1.SkuInput{{Id: p.GetSkus()[0].GetId(), Code: p.GetSkus()[0].GetCode(), PriceYen: 1200}},
	})); err != nil {
		e.t.Fatal(err)
	}
}

func startImageTests(t *testing.T) (*imageTests, *catalogv1.Product) {
	e := start(t)
	c := catalogv1connect.NewImageTestServiceClient(http.DefaultClient, e.url, testkit.As(authn.Principal{Subject: "s", Kind: authn.KindSeller, ShopIDs: []string{"a"}}))
	p := e.create("a", "茶碗", "A-1")
	e.publish(p)
	return &imageTests{env: e, ImageTestServiceClient: c}, p
}

// TestImageTest は、写真のテストを始め、期間が過ぎてから、試した写真を1枚目にする。
func TestImageTest(t *testing.T) {
	e, p := startImageTests(t)
	for name, c := range map[string]struct {
		change func(*catalogv1.StartImageTestRequest)
		want   connect.Code
	}{
		"いまと同じ写真": {func(r *catalogv1.StartImageTestRequest) { r.ImageUrl = photo1 }, connect.CodeInvalidArgument},
		"httpの写真": {func(r *catalogv1.StartImageTestRequest) { r.ImageUrl = "http://img.example.com/2.jpg" }, connect.CodeInvalidArgument},
		"期間が短い":   {func(r *catalogv1.StartImageTestRequest) { r.Days = 6 }, connect.CodeInvalidArgument},
		"ほかの店舗":   {func(r *catalogv1.StartImageTestRequest) { r.ShopId = "b" }, connect.CodePermissionDenied},
	} {
		_, err := e.start(p, c.change)
		wantCode(t, name, err, c.want)
	}
	_, err := e.start(e.create("a", "下書き", "A-2"), nil)
	wantCode(t, "下書きの商品", err, connect.CodeFailedPrecondition)
	other := e.create("b", "皿", "B-1")
	_, err = e.start(&catalogv1.Product{ShopId: "a", Id: other.GetId()}, nil)
	wantCode(t, "ほかの店舗の商品", err, connect.CodeNotFound)

	key := func(r *catalogv1.StartImageTestRequest) { r.IdempotencyKey = "same" }
	test, err := e.start(p, key)
	if err != nil {
		t.Fatal(err)
	}
	if test.GetState() != testRunning || test.GetImageUrlA() != photo1 || test.GetImageUrlB() != photo2 || test.GetProductName() != "茶碗" || test.GetEndsAt().AsTime().Sub(test.GetStartedAt().AsTime()).Hours() != 14*24 {
		t.Errorf("got %v", test)
	}
	if again, err := e.start(p, key); err != nil || again.GetId() != test.GetId() {
		t.Errorf("送り直し: got %v, %v", again, err)
	}
	_, err = e.start(p, nil)
	wantCode(t, "同じ商品で2つ目", err, connect.CodeFailedPrecondition)
	if n := e.running(); n != 1 {
		t.Errorf("期間中: got %d", n)
	}
	e.shopEvent("a", "suspended", &sellerv1.ShopSuspended{Revision: 2})
	if n := e.running(); n != 0 {
		t.Errorf("休止中の店舗: got %d", n)
	}
	e.shopEvent("a", "active", &sellerv1.ShopResumed{Revision: 3})
	e.update(p, photo1, photo2) // 1枚目が同じなら続ける

	if _, err := e.app.DB.Exec(t.Context(), `UPDATE image_tests SET started_at = now() - interval '15 days', ends_at = now() - interval '1 day'`); err != nil {
		t.Fatal(err)
	}
	if l := e.list(&catalogv1.ListImageTestsRequest{UnfinishedOnly: true, ProductId: p.GetId()}); len(l) != 1 || l[0].GetState() != testAwaiting {
		t.Errorf("期間の後: got %v", l)
	}
	if n := e.running(); n != 0 {
		t.Errorf("期間の後にも出ている: got %d", n)
	}
	_, err = e.finish("a", test.GetId(), 0)
	wantCode(t, "選ばずに終える", err, connect.CodeInvalidArgument)
	_, err = e.finish("b", test.GetId(), imageB)
	wantCode(t, "ほかの店舗が終える", err, connect.CodePermissionDenied)
	done, err := e.finish("a", test.GetId(), imageB)
	if err != nil || done.GetState() != testFinished || done.GetAdopted() != imageB {
		t.Fatalf("got %v, %v", done, err)
	}
	if got := e.images(p); !slices.Equal(got, []string{photo2, photo1}) {
		t.Errorf("Bを選んだ後の写真: got %v", got)
	}
	_, err = e.finish("a", test.GetId(), imageA)
	wantCode(t, "2回終える", err, connect.CodeFailedPrecondition)

	// いまの1枚目を選ぶと、写真は変わらない。
	test, err = e.start(p, func(r *catalogv1.StartImageTestRequest) { r.ImageUrl = "https://img.example.com/3.jpg" })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.finish("a", test.GetId(), imageA); err != nil {
		t.Fatal(err)
	}
	if got := e.images(p); !slices.Equal(got, []string{photo2, photo1}) {
		t.Errorf("Aを選んだ後の写真: got %v", got)
	}
	if l := e.list(&catalogv1.ListImageTestsRequest{}); len(l) != 2 || l[0].GetId() != test.GetId() {
		t.Errorf("一覧: got %v", l)
	}
}

// TestImageTestEnds は、商品が変わると、写真を入れ替えずにテストが終わることを確かめる。
func TestImageTestEnds(t *testing.T) {
	e, p := startImageTests(t)
	for name, change := range map[string]func(){
		"1枚目の写真を変える": func() { e.update(p, "https://img.example.com/9.jpg"); e.update(p, photo1) },
		"公開をやめる": func() {
			if _, err := e.seller("a").UnpublishProduct(t.Context(), connect.NewRequest(&catalogv1.UnpublishProductRequest{ShopId: "a", ProductId: p.GetId()})); err != nil {
				t.Fatal(err)
			}
			e.publish(p)
		},
	} {
		test, err := e.start(p, nil)
		if err != nil {
			t.Fatal(err)
		}
		change()
		l := e.list(&catalogv1.ListImageTestsRequest{})
		if l[0].GetId() != test.GetId() || l[0].GetState() != testFinished || l[0].GetAdopted() != 0 {
			t.Errorf("%s: got %v", name, l[0])
		}
		if got := e.images(p); !slices.Equal(got, []string{photo1}) {
			t.Errorf("%s: 写真が変わった: %v", name, got)
		}
	}
}

// TestImageTestFullGallery は、写真が上限まであるときに、いまの1枚目と入れ替わることを確かめる。
func TestImageTestFullGallery(t *testing.T) {
	e, p := startImageTests(t)
	urls := []string{photo1}
	for i := range 19 {
		urls = append(urls, fmt.Sprintf("https://img.example.com/more-%d.jpg", i))
	}
	e.update(p, urls...)
	test, err := e.start(p, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.finish("a", test.GetId(), imageB); err != nil {
		t.Fatal(err)
	}
	if got := e.images(p); len(got) != 20 || got[0] != photo2 || got[1] != urls[1] {
		t.Errorf("got %v", got)
	}
}
