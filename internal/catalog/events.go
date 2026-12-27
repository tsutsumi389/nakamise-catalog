package catalog

import (
	"context"

	"github.com/jackc/pgx/v5"
	sellerv1 "github.com/tsutsumi389/nakamise-contracts/gen/go/nakamise/seller/v1"
	"github.com/tsutsumi389/nakamise-service-kit/event"

	"github.com/tsutsumi389/nakamise-catalog/internal/store"
)

// Subscribe は、店舗の状態を写すイベントを登録する。
// 届く順番が前後しても、番号の大きいほうだけが残る。
func Subscribe(s *event.Subscriber) {
	set := func(ctx context.Context, tx pgx.Tx, m event.Meta, status string, revision int64) error {
		return store.New(tx).UpsertShop(ctx, store.UpsertShopParams{ShopID: m.ShopID, Status: status, Revision: revision})
	}
	event.On(s, func(ctx context.Context, tx pgx.Tx, m event.Meta, e *sellerv1.ShopApproved) error {
		return set(ctx, tx, m, "active", e.GetRevision())
	})
	event.On(s, func(ctx context.Context, tx pgx.Tx, m event.Meta, e *sellerv1.ShopSuspended) error {
		return set(ctx, tx, m, "suspended", e.GetRevision())
	})
	event.On(s, func(ctx context.Context, tx pgx.Tx, m event.Meta, e *sellerv1.ShopResumed) error {
		return set(ctx, tx, m, "active", e.GetRevision())
	})
	event.On(s, func(ctx context.Context, tx pgx.Tx, m event.Meta, e *sellerv1.ShopClosed) error {
		return set(ctx, tx, m, "closed", e.GetRevision())
	})
}
