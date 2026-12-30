package main

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"connectrpc.com/connect"
	catalogv1 "github.com/tsutsumi389/nakamise-contracts/gen/go/nakamise/catalog/v1"
	"github.com/tsutsumi389/nakamise-contracts/gen/go/nakamise/catalog/v1/catalogv1connect"
	sellerv1 "github.com/tsutsumi389/nakamise-contracts/gen/go/nakamise/seller/v1"
	"github.com/tsutsumi389/nakamise-service-kit/authn"
	"github.com/tsutsumi389/nakamise-service-kit/testkit"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func (e *env) features(p authn.Principal) catalogv1connect.FeatureServiceClient {
	return catalogv1connect.NewFeatureServiceClient(http.DefaultClient, e.url, testkit.As(p))
}

func (e *env) editor() catalogv1connect.FeatureServiceClient {
	return e.features(authn.Principal{Subject: "staff", Kind: authn.KindStaff, Roles: []string{"product_reviewer"}})
}

func (e *env) guest() catalogv1connect.FeatureServiceClient {
	return e.features(authn.Principal{Subject: "g", Kind: authn.KindGuest})
}

func items(products ...*catalogv1.Product) []*catalogv1.FeatureItem {
	res := make([]*catalogv1.FeatureItem, len(products))
	for i, p := range products {
		res[i] = &catalogv1.FeatureItem{ProductId: p.GetId(), Comment: "おすすめ"}
	}
	return res
}

func (e *env) listed() []*catalogv1.FeatureSummary {
	e.t.Helper()
	res, err := e.guest().ListPublicFeatures(e.t.Context(), connect.NewRequest(&catalogv1.ListPublicFeaturesRequest{}))
	if err != nil {
		e.t.Fatal(err)
	}
	return res.Msg.GetFeatures()
}

func TestFeature(t *testing.T) {
	e := start(t)
	ctx, staff := t.Context(), e.editor()
	a1, a2, b1, b2 := e.create("a", "茶碗", "A1"), e.create("a", "皿", "A2"), e.create("b", "湯のみ", "B1"), e.create("b", "箸", "B2")
	for _, p := range []*catalogv1.Product{a1, a2, b1} {
		e.publish(p)
	}
	content := &catalogv1.FeatureContent{Title: "母の日の贈り物", Lead: "毎日使えるうつわを選びました", Sections: []*catalogv1.FeatureSection{
		{Heading: "うつわ", Items: items(a1, a2)}, {Heading: "お茶の時間", Items: items(b2)},
	}}
	create := &catalogv1.CreateFeatureRequest{Content: content, IdempotencyKey: "k"}
	for _, kind := range []authn.Principal{
		{Subject: "s", Kind: authn.KindSeller, ShopIDs: []string{"a"}},
		{Subject: "support", Kind: authn.KindStaff, Roles: []string{"support"}},
	} {
		_, err := e.features(kind).CreateFeature(ctx, connect.NewRequest(create))
		wantCode(t, "役割のない人が作る", err, connect.CodePermissionDenied)
		_, err = e.features(kind).ListFeatures(ctx, connect.NewRequest(&catalogv1.ListFeaturesRequest{}))
		wantCode(t, "役割のない人が一覧を見る", err, connect.CodePermissionDenied)
	}
	created, err := staff.CreateFeature(ctx, connect.NewRequest(create))
	if err != nil {
		t.Fatal(err)
	}
	f := created.Msg.GetFeature()
	id := f.GetId()
	if f.GetState() != catalogv1.FeatureState_FEATURE_STATE_DRAFT || len(f.GetProducts()) != 3 || f.GetProducts()[2].GetVisible() {
		t.Fatalf("got %v", f)
	}
	if again, err := staff.CreateFeature(ctx, connect.NewRequest(create)); err != nil || again.Msg.GetFeature().GetId() != id {
		t.Fatalf("送り直しで増えました: %v %v", again, err)
	}
	public := connect.NewRequest(&catalogv1.GetPublicFeatureRequest{FeatureId: id})
	_, err = e.guest().GetPublicFeature(ctx, public)
	wantCode(t, "下書きを見る", err, connect.CodeNotFound)
	_, err = staff.PublishFeature(ctx, connect.NewRequest(&catalogv1.PublishFeatureRequest{FeatureId: id}))
	wantCode(t, "見せられる商品が2点での公開", err, connect.CodeFailedPrecondition)

	content.Sections[1].Items = items(b2, b1)
	update := func(revision int64) (*catalogv1.Feature, error) {
		res, err := staff.UpdateFeature(ctx, connect.NewRequest(&catalogv1.UpdateFeatureRequest{FeatureId: id, Content: content, Revision: revision}))
		if err != nil {
			return nil, err
		}
		return res.Msg.GetFeature(), nil
	}
	if f, err = update(1); err != nil || f.GetRevision() != 2 {
		t.Fatalf("got %v %v", f, err)
	}
	_, err = update(1)
	wantCode(t, "古い内容での上書き", err, connect.CodeAborted)
	if _, err := staff.PublishFeature(ctx, connect.NewRequest(&catalogv1.PublishFeatureRequest{FeatureId: id})); err != nil {
		t.Fatal(err)
	}
	_, err = staff.DeleteFeature(ctx, connect.NewRequest(&catalogv1.DeleteFeatureRequest{FeatureId: id}))
	wantCode(t, "公開中の削除", err, connect.CodeFailedPrecondition)

	got, err := e.guest().GetPublicFeature(ctx, public)
	if err != nil {
		t.Fatal(err)
	}
	if s := got.Msg.GetFeature().GetSections(); len(s) != 2 || len(s[1].GetItems()) != 1 || s[1].GetItems()[0].GetProductId() != b1.GetId() {
		t.Fatalf("公開していない商品が残っています: %v", s)
	}
	if l := e.listed(); len(l) != 1 || len(l[0].GetImageUrls()) != 3 {
		t.Fatalf("got %v", l)
	}

	// 店舗が休むと、その店舗の商品だけが消える。
	e.shopEvent("b", "suspended", &sellerv1.ShopSuspended{Revision: 2})
	if got, err = e.guest().GetPublicFeature(ctx, public); err != nil || len(got.Msg.GetFeature().GetSections()) != 1 {
		t.Fatalf("got %v %v", got, err)
	}
	e.shopEvent("b", "active", &sellerv1.ShopResumed{Revision: 3})

	// 期間の外では見えない。
	state := func(want catalogv1.FeatureState) {
		t.Helper()
		res, err := staff.ListFeatures(ctx, connect.NewRequest(&catalogv1.ListFeaturesRequest{State: want}))
		if err != nil || len(res.Msg.GetFeatures()) != 1 || res.Msg.GetFeatures()[0].GetState() != want {
			t.Fatalf("%v: got %v %v", want, res, err)
		}
		if running := want == catalogv1.FeatureState_FEATURE_STATE_RUNNING; (len(e.listed()) == 1) != running {
			t.Fatalf("%v: お客さまの一覧が違います", want)
		}
	}
	state(catalogv1.FeatureState_FEATURE_STATE_RUNNING)
	content.StartsAt = timestamppb.New(time.Now().Add(time.Hour))
	if _, err = update(3); err != nil {
		t.Fatal(err)
	}
	state(catalogv1.FeatureState_FEATURE_STATE_SCHEDULED)
	content.StartsAt, content.EndsAt = nil, timestamppb.New(time.Now().Add(-time.Hour))
	if _, err = update(4); err != nil {
		t.Fatal(err)
	}
	state(catalogv1.FeatureState_FEATURE_STATE_ENDED)
	if _, err := staff.UnpublishFeature(ctx, connect.NewRequest(&catalogv1.UnpublishFeatureRequest{FeatureId: id})); err != nil {
		t.Fatal(err)
	}
	state(catalogv1.FeatureState_FEATURE_STATE_DRAFT)
	_, err = staff.PublishFeature(ctx, connect.NewRequest(&catalogv1.PublishFeatureRequest{FeatureId: id}))
	wantCode(t, "期間が過ぎた特集の公開", err, connect.CodeFailedPrecondition)
	if _, err := staff.DeleteFeature(ctx, connect.NewRequest(&catalogv1.DeleteFeatureRequest{FeatureId: id})); err != nil {
		t.Fatal(err)
	}
	_, err = staff.GetFeature(ctx, connect.NewRequest(&catalogv1.GetFeatureRequest{FeatureId: id}))
	wantCode(t, "消した特集", err, connect.CodeNotFound)

	var actions []string
	if err := e.app.DB.QueryRow(ctx, `SELECT array_agg(action ORDER BY id) FROM kit.audit_log WHERE target = $1`, id).Scan(&actions); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(actions, "feature.publish") || actions[len(actions)-1] != "feature.delete" {
		t.Fatalf("操作の記録 = %v", actions)
	}
}

func TestFeatureInputs(t *testing.T) {
	e := start(t)
	p := e.create("a", "茶碗", "A1")
	valid := func() *catalogv1.FeatureContent {
		return &catalogv1.FeatureContent{Title: "題", Lead: "紹介", Sections: []*catalogv1.FeatureSection{{Items: items(p)}}}
	}
	for name, change := range map[string]func(*catalogv1.FeatureContent){
		"題なし":  func(c *catalogv1.FeatureContent) { c.Title = " " },
		"商品なし": func(c *catalogv1.FeatureContent) { c.Sections[0].Items = nil },
		"同じ商品": func(c *catalogv1.FeatureContent) { c.Sections[0].Items = items(p, p) },
		"ない商品": func(c *catalogv1.FeatureContent) { c.Sections[0].Items[0].ProductId = e.category },
		"見出しなしの2段": func(c *catalogv1.FeatureContent) {
			c.Sections = append(c.Sections, &catalogv1.FeatureSection{Heading: "2"})
		},
		"http の画像": func(c *catalogv1.FeatureContent) { c.ImageUrl = "http://example.com/a.png" },
		"逆の期間": func(c *catalogv1.FeatureContent) {
			c.StartsAt, c.EndsAt = timestamppb.New(time.Unix(200, 0)), timestamppb.New(time.Unix(100, 0))
		},
	} {
		c := valid()
		change(c)
		_, err := e.editor().CreateFeature(t.Context(), connect.NewRequest(&catalogv1.CreateFeatureRequest{Content: c, IdempotencyKey: name}))
		wantCode(t, name, err, connect.CodeInvalidArgument)
	}
	if _, err := e.editor().CreateFeature(t.Context(), connect.NewRequest(&catalogv1.CreateFeatureRequest{Content: valid(), IdempotencyKey: "ok"})); err != nil {
		t.Fatal(err)
	}
}
