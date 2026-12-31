package catalog

import (
	"context"
	"errors"
	"slices"
	"time"
	"uuid"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	catalogv1 "github.com/tsutsumi389/nakamise-contracts/gen/go/nakamise/catalog/v1"
	"github.com/tsutsumi389/nakamise-service-kit/audit"
	"github.com/tsutsumi389/nakamise-service-kit/authn"
	"github.com/tsutsumi389/nakamise-service-kit/postgres"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/tsutsumi389/nakamise-catalog/internal/store"
)

const (
	defaultTestDays, minTestDays, maxTestDays = 14, 7, 60
	maxShopTests                              = 20
)

var variantNames = map[catalogv1.ImageVariant]string{
	catalogv1.ImageVariant_IMAGE_VARIANT_A: "a",
	catalogv1.ImageVariant_IMAGE_VARIANT_B: "b",
}

// ImageTestHandler は ImageTestService の実装。商品を変える手順は CatalogService と同じものを使う。
type ImageTestHandler struct{ *Handler }

func testNotFound() error {
	return connect.NewError(connect.CodeNotFound, errors.New("写真のテストが見つかりません"))
}

func (h *ImageTestHandler) ListRunningImageTests(ctx context.Context, _ *connect.Request[catalogv1.ListRunningImageTestsRequest]) (*connect.Response[catalogv1.ListRunningImageTestsResponse], error) {
	rows, err := store.New(h.DB).ListRunningImageTests(ctx)
	if err != nil {
		return nil, err
	}
	res := &catalogv1.ListRunningImageTestsResponse{}
	for _, r := range rows {
		res.Tests = append(res.Tests, toImageTest(r.ImageTest, r.ProductName, time.Now()))
	}
	return connect.NewResponse(res), nil
}

func (h *ImageTestHandler) ListImageTests(ctx context.Context, req *connect.Request[catalogv1.ListImageTestsRequest]) (*connect.Response[catalogv1.ListImageTestsResponse], error) {
	m := req.Msg
	if err := authn.RequireShop(ctx, m.GetShopId()); err != nil {
		return nil, err
	}
	before, size, err := newestFirst(m.GetPageToken(), m.GetPageSize())
	if err != nil {
		return nil, err
	}
	rows, err := store.New(h.DB).ListImageTests(ctx, store.ListImageTestsParams{
		ShopID: m.GetShopId(), ProductID: m.GetProductId(), UnfinishedOnly: m.GetUnfinishedOnly(), Before: before, MaxRows: size + 1,
	})
	if err != nil {
		return nil, err
	}
	res := &catalogv1.ListImageTestsResponse{}
	if len(rows) > int(size) {
		rows = rows[:size]
		res.NextPageToken = rows[size-1].ImageTest.ID
	}
	for _, r := range rows {
		res.Tests = append(res.Tests, toImageTest(r.ImageTest, r.ProductName, time.Now()))
	}
	return connect.NewResponse(res), nil
}

func (h *ImageTestHandler) StartImageTest(ctx context.Context, req *connect.Request[catalogv1.StartImageTestRequest]) (*connect.Response[catalogv1.StartImageTestResponse], error) {
	m, days := req.Msg, req.Msg.GetDays()
	if err := authn.RequireSeller(ctx, m.GetShopId()); err != nil {
		return nil, err
	}
	if days == 0 {
		days = defaultTestDays
	}
	switch {
	case !isUUID(m.GetProductId()):
		return nil, notFound()
	case !isImageURL(m.GetImageUrl()):
		return nil, invalid("試す写真は https のURLで指定してください")
	case days < minTestDays || days > maxTestDays:
		return nil, invalid("期間は7日から60日です")
	case !lengthBetween(m.GetIdempotencyKey(), 1, 100):
		return nil, invalid("idempotency_key は1から100文字です")
	}
	var res *catalogv1.ImageTest
	err := postgres.InTx(ctx, h.DB, func(tx pgx.Tx) error {
		q, now := store.New(tx), time.Now()
		p, err := q.LockProduct(ctx, store.LockProductParams{ShopID: m.GetShopId(), ID: m.GetProductId()})
		if err != nil {
			return orNotFound(err)
		}
		t, err := q.GetImageTestByKey(ctx, store.GetImageTestByKeyParams{ShopID: p.ShopID, IdempotencyKey: m.GetIdempotencyKey()})
		if err == nil { // 送り直し
			res = toImageTest(t, p.Name, now)
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		switch {
		case p.Status != statusPublished:
			return refused("公開中の商品だけがテストできます")
		case len(p.ImageUrls) == 0:
			return refused("先に、いま見せる1枚目の写真を登録してください")
		case p.ImageUrls[0] == m.GetImageUrl():
			return invalid("いまの1枚目と違う写真を選んでください")
		}
		open, err := q.CountUnfinishedImageTests(ctx, p.ShopID)
		if err != nil {
			return err
		}
		if open >= maxShopTests {
			return refused("同時に行えるテストは20件までです。先にほかのテストを終えてください")
		}
		n, err := q.InsertImageTest(ctx, store.InsertImageTestParams{
			ID: uuid.NewV7().String(), ShopID: p.ShopID, ProductID: p.ID, IdempotencyKey: m.GetIdempotencyKey(),
			ImageUrlA: p.ImageUrls[0], ImageUrlB: m.GetImageUrl(), StartedAt: now, EndsAt: now.Add(time.Duration(days) * 24 * time.Hour),
		})
		if err != nil {
			return err
		}
		if n == 0 {
			return refused("この商品では、ほかのテストを行っています。先にそのテストを終えてください")
		}
		if t, err = q.GetImageTestByKey(ctx, store.GetImageTestByKeyParams{ShopID: p.ShopID, IdempotencyKey: m.GetIdempotencyKey()}); err != nil {
			return err
		}
		res, err = h.recordTest(ctx, tx, t, p.Name, "image_test.start", now)
		return err
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&catalogv1.StartImageTestResponse{Test: res}), nil
}

func (h *ImageTestHandler) FinishImageTest(ctx context.Context, req *connect.Request[catalogv1.FinishImageTestRequest]) (*connect.Response[catalogv1.FinishImageTestResponse], error) {
	m, adopt := req.Msg, variantNames[req.Msg.GetAdopt()]
	if err := authn.RequireSeller(ctx, m.GetShopId()); err != nil {
		return nil, err
	}
	if adopt == "" {
		return nil, invalid("これから見せる写真を選んでください")
	}
	if !isUUID(m.GetTestId()) {
		return nil, testNotFound()
	}
	var res *catalogv1.ImageTest
	err := postgres.InTx(ctx, h.DB, func(tx pgx.Tx) error {
		q, now := store.New(tx), time.Now()
		t, err := q.GetImageTest(ctx, store.GetImageTestParams{ShopID: m.GetShopId(), ID: m.GetTestId()})
		if errors.Is(err, pgx.ErrNoRows) {
			return testNotFound()
		}
		if err != nil {
			return err
		}
		// テストを変えるときは、必ず商品を占有する。商品の変更と重なっても、どちらかが先に終わる。
		p, err := q.LockProduct(ctx, store.LockProductParams{ShopID: t.ShopID, ID: t.ProductID})
		if err != nil {
			return err
		}
		if t, err = q.GetImageTest(ctx, store.GetImageTestParams{ShopID: t.ShopID, ID: t.ID}); err != nil {
			return err
		}
		if t.FinishedAt.Valid {
			return refused("このテストは、もう終えてあります")
		}
		if t, err = q.FinishImageTest(ctx, store.FinishImageTestParams{
			ShopID: t.ShopID, ID: t.ID, FinishedAt: pgtype.Timestamptz{Time: now, Valid: true}, Adopted: pgtype.Text{String: adopt, Valid: true},
		}); err != nil {
			return err
		}
		if res, err = h.recordTest(ctx, tx, t, p.Name, "image_test.finish", now); err != nil || adopt == "a" {
			return err
		}
		p.ImageUrls = promote(p.ImageUrls, t.ImageUrlB)
		before := p.Status
		if p, err = q.UpdateProduct(ctx, updateParams(p)); err != nil {
			return err
		}
		_, err = h.record(ctx, tx, p, "product.update", before)
		return err
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&catalogv1.FinishImageTestResponse{Test: res}), nil
}

// promote は、写真を1枚目にする。上限を超えるときは、いまの1枚目を外す。
func promote(urls []string, first string) []string {
	rest := slices.DeleteFunc(slices.Clone(urls), func(u string) bool { return u == first })
	if len(rest) == maxImages {
		rest = rest[1:]
	}
	return append([]string{first}, rest...)
}

// endImageTest は、公開をやめたか、1枚目の写真が変わった商品のテストを終える。商品を占有してから呼ぶ。
func (h *Handler) endImageTest(ctx context.Context, tx pgx.Tx, p store.Product) error {
	q, now := store.New(tx), time.Now()
	t, err := q.GetUnfinishedImageTest(ctx, store.GetUnfinishedImageTestParams{ShopID: p.ShopID, ProductID: p.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if p.Status == statusPublished && len(p.ImageUrls) > 0 && p.ImageUrls[0] == t.ImageUrlA {
		return nil
	}
	if t, err = q.FinishImageTest(ctx, store.FinishImageTestParams{ShopID: t.ShopID, ID: t.ID, FinishedAt: pgtype.Timestamptz{Time: now, Valid: true}}); err != nil {
		return err
	}
	_, err = h.recordTest(ctx, tx, t, p.Name, "image_test.end", now)
	return err
}

func (h *Handler) recordTest(ctx context.Context, tx pgx.Tx, t store.ImageTest, productName, action string, now time.Time) (*catalogv1.ImageTest, error) {
	res := toImageTest(t, productName, now)
	if err := h.Outbox.Add(ctx, tx, t.ShopID, now, &catalogv1.ImageTestChanged{Test: res}); err != nil {
		return nil, err
	}
	return res, audit.Record(ctx, tx, audit.Entry{ShopID: t.ShopID, Action: action, Target: t.ID, Detail: map[string]any{
		"product_id": t.ProductID, "image_url_a": t.ImageUrlA, "image_url_b": t.ImageUrlB, "ends_at": t.EndsAt, "adopted": t.Adopted.String,
	}})
}

func toImageTest(t store.ImageTest, productName string, now time.Time) *catalogv1.ImageTest {
	res := &catalogv1.ImageTest{
		Id: t.ID, ShopId: t.ShopID, ProductId: t.ProductID, ProductName: productName, ImageUrlA: t.ImageUrlA, ImageUrlB: t.ImageUrlB,
		State: catalogv1.ImageTestState_IMAGE_TEST_STATE_RUNNING, StartedAt: timestamppb.New(t.StartedAt), EndsAt: timestamppb.New(t.EndsAt),
		Adopted: keyOf(variantNames, t.Adopted.String),
	}
	switch {
	case t.FinishedAt.Valid:
		res.State, res.FinishedAt = catalogv1.ImageTestState_IMAGE_TEST_STATE_FINISHED, timestamppb.New(t.FinishedAt.Time)
	case !now.Before(t.EndsAt):
		res.State = catalogv1.ImageTestState_IMAGE_TEST_STATE_AWAITING_DECISION
	}
	return res
}
