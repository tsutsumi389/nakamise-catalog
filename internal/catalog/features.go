package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"uuid"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	catalogv1 "github.com/tsutsumi389/nakamise-contracts/gen/go/nakamise/catalog/v1"
	"github.com/tsutsumi389/nakamise-service-kit/audit"
	"github.com/tsutsumi389/nakamise-service-kit/authn"
	"github.com/tsutsumi389/nakamise-service-kit/postgres"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/tsutsumi389/nakamise-catalog/internal/store"
)

const (
	maxSections        = 10
	maxSectionItems    = 20
	maxFeatureProducts = 60
	// 商品の少ない特集を、お客さまに見せない。
	minPublishedProducts = 3
	maxPriority          = 100
	summaryImages        = 4

	defaultPublicFeatures = 20
	maxPublicFeatures     = 50
)

// FeatureHandler は FeatureService の実装。
type FeatureHandler struct{ DB *pgxpool.Pool }

// section は、特集の段をDBに保存する形。
type section struct {
	Heading string `json:"heading,omitempty"`
	Text    string `json:"text,omitempty"`
	Items   []item `json:"items"`
}

type item struct {
	ProductID string `json:"product_id"`
	Comment   string `json:"comment,omitempty"`
}

var featureStates = map[catalogv1.FeatureState]string{
	catalogv1.FeatureState_FEATURE_STATE_UNSPECIFIED: "",
	catalogv1.FeatureState_FEATURE_STATE_DRAFT:       "draft",
	catalogv1.FeatureState_FEATURE_STATE_SCHEDULED:   "scheduled",
	catalogv1.FeatureState_FEATURE_STATE_RUNNING:     "running",
	catalogv1.FeatureState_FEATURE_STATE_ENDED:       "ended",
}

// stateOf は、いまの状態を返す。決め方は、queries.sql の ListFeatures と揃える。
func stateOf(f store.Feature, now time.Time) catalogv1.FeatureState {
	switch {
	case !f.PublishedAt.Valid:
		return catalogv1.FeatureState_FEATURE_STATE_DRAFT
	case f.EndsAt.Valid && !f.EndsAt.Time.After(now):
		return catalogv1.FeatureState_FEATURE_STATE_ENDED
	case f.StartsAt.Valid && f.StartsAt.Time.After(now):
		return catalogv1.FeatureState_FEATURE_STATE_SCHEDULED
	}
	return catalogv1.FeatureState_FEATURE_STATE_RUNNING
}

func featureNotFound(err error) error {
	if err == nil || errors.Is(err, pgx.ErrNoRows) {
		return connect.NewError(connect.CodeNotFound, errors.New("特集が見つかりません"))
	}
	return err
}

func (h *FeatureHandler) ListPublicFeatures(ctx context.Context, req *connect.Request[catalogv1.ListPublicFeaturesRequest]) (*connect.Response[catalogv1.ListPublicFeaturesResponse], error) {
	limit := req.Msg.GetLimit()
	if limit <= 0 {
		limit = defaultPublicFeatures
	}
	q := store.New(h.DB)
	rows, err := q.ListRunningFeatures(ctx, min(limit, maxPublicFeatures))
	if err != nil {
		return nil, err
	}
	products, err := productsOf(ctx, q, rows)
	if err != nil {
		return nil, err
	}
	res := &catalogv1.ListPublicFeaturesResponse{}
	for _, f := range rows {
		p, err := toPublicFeature(f, products)
		if err != nil {
			return nil, err
		}
		if len(p.GetSections()) > 0 {
			res.Features = append(res.Features, p.GetSummary())
		}
	}
	return connect.NewResponse(res), nil
}

func (h *FeatureHandler) GetPublicFeature(ctx context.Context, req *connect.Request[catalogv1.GetPublicFeatureRequest]) (*connect.Response[catalogv1.GetPublicFeatureResponse], error) {
	if !isUUID(req.Msg.GetFeatureId()) {
		return nil, featureNotFound(nil)
	}
	q := store.New(h.DB)
	f, err := q.GetFeature(ctx, req.Msg.GetFeatureId())
	if err != nil {
		return nil, featureNotFound(err)
	}
	if stateOf(f, time.Now()) != catalogv1.FeatureState_FEATURE_STATE_RUNNING {
		return nil, featureNotFound(nil)
	}
	products, err := productsOf(ctx, q, []store.Feature{f})
	if err != nil {
		return nil, err
	}
	p, err := toPublicFeature(f, products)
	if err != nil {
		return nil, err
	}
	if len(p.GetSections()) == 0 {
		return nil, featureNotFound(nil)
	}
	return connect.NewResponse(&catalogv1.GetPublicFeatureResponse{Feature: p}), nil
}

func (h *FeatureHandler) ListFeatures(ctx context.Context, req *connect.Request[catalogv1.ListFeaturesRequest]) (*connect.Response[catalogv1.ListFeaturesResponse], error) {
	if err := requireEditor(ctx); err != nil {
		return nil, err
	}
	state, ok := featureStates[req.Msg.GetState()]
	if !ok {
		return nil, invalid("state が正しくありません")
	}
	before, size, err := newestFirst(req.Msg.GetPageToken(), req.Msg.GetPageSize())
	if err != nil {
		return nil, err
	}
	q := store.New(h.DB)
	rows, err := q.ListFeatures(ctx, store.ListFeaturesParams{Before: before, State: state, MaxRows: size + 1})
	if err != nil {
		return nil, err
	}
	res := &catalogv1.ListFeaturesResponse{}
	if len(rows) > int(size) {
		rows = rows[:size]
		res.NextPageToken = rows[size-1].ID
	}
	products, err := productsOf(ctx, q, rows)
	if err != nil {
		return nil, err
	}
	for _, f := range rows {
		p, err := toFeature(f, products)
		if err != nil {
			return nil, err
		}
		res.Features = append(res.Features, p)
	}
	return connect.NewResponse(res), nil
}

func (h *FeatureHandler) GetFeature(ctx context.Context, req *connect.Request[catalogv1.GetFeatureRequest]) (*connect.Response[catalogv1.GetFeatureResponse], error) {
	if err := requireEditor(ctx); err != nil {
		return nil, err
	}
	if !isUUID(req.Msg.GetFeatureId()) {
		return nil, featureNotFound(nil)
	}
	q := store.New(h.DB)
	f, err := q.GetFeature(ctx, req.Msg.GetFeatureId())
	if err != nil {
		return nil, featureNotFound(err)
	}
	res, err := load(ctx, q, f)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&catalogv1.GetFeatureResponse{Feature: res}), nil
}

func (h *FeatureHandler) CreateFeature(ctx context.Context, req *connect.Request[catalogv1.CreateFeatureRequest]) (*connect.Response[catalogv1.CreateFeatureResponse], error) {
	if err := requireEditor(ctx); err != nil {
		return nil, err
	}
	key := req.Msg.GetIdempotencyKey()
	if !lengthBetween(key, 1, 100) {
		return nil, invalid("idempotency_key は1から100文字です")
	}
	var c store.Feature
	if err := readFeature(req.Msg.GetContent(), &c); err != nil {
		return nil, err
	}
	var res *catalogv1.Feature
	err := postgres.InTx(ctx, h.DB, func(tx pgx.Tx) error {
		q := store.New(tx)
		n, err := q.InsertFeature(ctx, store.InsertFeatureParams{
			ID: uuid.NewV7().String(), IdempotencyKey: key, Title: c.Title, Lead: c.Lead, ImageUrl: c.ImageUrl,
			Sections: c.Sections, StartsAt: c.StartsAt, EndsAt: c.EndsAt, Priority: c.Priority,
		})
		if err != nil {
			return err
		}
		f, err := q.GetFeatureByKey(ctx, key)
		if err != nil {
			return err
		}
		if res, err = load(ctx, q, f); err != nil || n == 0 { // 0 なら送り直し
			return err
		}
		if err := checkProducts(res); err != nil {
			return err
		}
		return recordFeature(ctx, tx, res, "feature.create")
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&catalogv1.CreateFeatureResponse{Feature: res}), nil
}

func (h *FeatureHandler) UpdateFeature(ctx context.Context, req *connect.Request[catalogv1.UpdateFeatureRequest]) (*connect.Response[catalogv1.UpdateFeatureResponse], error) {
	res, err := h.change(ctx, req.Msg.GetFeatureId(), "feature.update", func(f *store.Feature) error {
		if f.Revision != req.Msg.GetRevision() {
			return connect.NewError(connect.CodeAborted, errors.New("読み取った後に、特集が変えられています。読み直してからやり直してください"))
		}
		return readFeature(req.Msg.GetContent(), f)
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&catalogv1.UpdateFeatureResponse{Feature: res}), nil
}

func (h *FeatureHandler) PublishFeature(ctx context.Context, req *connect.Request[catalogv1.PublishFeatureRequest]) (*connect.Response[catalogv1.PublishFeatureResponse], error) {
	res, err := h.change(ctx, req.Msg.GetFeatureId(), "feature.publish", func(f *store.Feature) error {
		now := time.Now()
		switch {
		case f.PublishedAt.Valid:
			return refused("この特集は、もう公開してあります")
		case f.EndsAt.Valid && !f.EndsAt.Time.After(now):
			return refused("終わる時刻が過ぎています。時刻を直してから公開してください")
		}
		f.PublishedAt = pgtype.Timestamptz{Time: now, Valid: true}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&catalogv1.PublishFeatureResponse{Feature: res}), nil
}

func (h *FeatureHandler) UnpublishFeature(ctx context.Context, req *connect.Request[catalogv1.UnpublishFeatureRequest]) (*connect.Response[catalogv1.UnpublishFeatureResponse], error) {
	res, err := h.change(ctx, req.Msg.GetFeatureId(), "feature.unpublish", func(f *store.Feature) error {
		if !f.PublishedAt.Valid {
			return refused("この特集は公開していません")
		}
		f.PublishedAt = pgtype.Timestamptz{}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&catalogv1.UnpublishFeatureResponse{Feature: res}), nil
}

func (h *FeatureHandler) DeleteFeature(ctx context.Context, req *connect.Request[catalogv1.DeleteFeatureRequest]) (*connect.Response[catalogv1.DeleteFeatureResponse], error) {
	if err := requireEditor(ctx); err != nil {
		return nil, err
	}
	if !isUUID(req.Msg.GetFeatureId()) {
		return nil, featureNotFound(nil)
	}
	err := postgres.InTx(ctx, h.DB, func(tx pgx.Tx) error {
		q := store.New(tx)
		f, err := q.LockFeature(ctx, req.Msg.GetFeatureId())
		if err != nil {
			return featureNotFound(err)
		}
		if f.PublishedAt.Valid {
			return refused("消せるのは下書きだけです。先に公開をやめてください")
		}
		res, err := load(ctx, q, f)
		if err != nil {
			return err
		}
		if err := q.DeleteFeature(ctx, f.ID); err != nil {
			return err
		}
		return recordFeature(ctx, tx, res, "feature.delete")
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&catalogv1.DeleteFeatureResponse{}), nil
}

// 特集は、すべての店舗の商品から選ぶので、運営だけが扱う。
func requireEditor(ctx context.Context) error {
	return authn.RequireStaffRole(ctx, roleProductReviewer, roleAdmin)
}

// change は特集を占有して fn を適用し、操作の記録を同じトランザクションで残す。
func (h *FeatureHandler) change(ctx context.Context, id, action string, fn func(*store.Feature) error) (*catalogv1.Feature, error) {
	if err := requireEditor(ctx); err != nil {
		return nil, err
	}
	if !isUUID(id) {
		return nil, featureNotFound(nil)
	}
	var res *catalogv1.Feature
	err := postgres.InTx(ctx, h.DB, func(tx pgx.Tx) error {
		q := store.New(tx)
		f, err := q.LockFeature(ctx, id)
		if err != nil {
			return featureNotFound(err)
		}
		if err := fn(&f); err != nil {
			return err
		}
		f, err = q.UpdateFeature(ctx, store.UpdateFeatureParams{
			ID: f.ID, Title: f.Title, Lead: f.Lead, ImageUrl: f.ImageUrl, Sections: f.Sections,
			StartsAt: f.StartsAt, EndsAt: f.EndsAt, Priority: f.Priority, PublishedAt: f.PublishedAt,
		})
		if err != nil {
			return err
		}
		if res, err = load(ctx, q, f); err != nil {
			return err
		}
		if err := checkProducts(res); err != nil {
			return err
		}
		return recordFeature(ctx, tx, res, action)
	})
	return res, err
}

// readFeature は、内容を確かめて、保存する形で f に写す。
func readFeature(c *catalogv1.FeatureContent, f *store.Feature) error {
	f.Title, f.Lead, f.ImageUrl, f.Priority = strings.TrimSpace(c.GetTitle()), strings.TrimSpace(c.GetLead()), c.GetImageUrl(), c.GetPriority()
	switch {
	case !lengthBetween(f.Title, 1, 40):
		return invalid("題は1から40文字です")
	case !lengthBetween(f.Lead, 1, 120):
		return invalid("紹介は1から120文字です")
	case f.ImageUrl != "" && !isImageURL(f.ImageUrl):
		return invalid("画像は https のURLで指定してください")
	case f.Priority < 0 || f.Priority > maxPriority:
		return invalid("優先度は0から100です")
	case len(c.GetSections()) < 1 || len(c.GetSections()) > maxSections:
		return invalid("段は1から10個です")
	}
	var err error
	if f.StartsAt, err = readTime(c.GetStartsAt()); err != nil {
		return err
	}
	if f.EndsAt, err = readTime(c.GetEndsAt()); err != nil {
		return err
	}
	if f.StartsAt.Valid && f.EndsAt.Valid && !f.EndsAt.Time.After(f.StartsAt.Time) {
		return invalid("終わりは、始まりより後にしてください")
	}
	sections, seen := make([]section, len(c.GetSections())), map[string]bool{}
	for i, in := range c.GetSections() {
		s := section{Heading: strings.TrimSpace(in.GetHeading()), Text: strings.TrimSpace(in.GetText())}
		switch {
		case !lengthBetween(s.Heading, 0, 60):
			return invalid("見出しは60文字までです")
		case s.Heading == "" && len(sections) > 1:
			return invalid("段が2つ以上あるときは、すべての段に見出しが要ります")
		case !lengthBetween(s.Text, 0, 1000):
			return invalid("段の文は1000文字までです")
		case len(in.GetItems()) < 1 || len(in.GetItems()) > maxSectionItems:
			return invalid("1つの段の商品は1から20点です")
		}
		for _, it := range in.GetItems() {
			id := strings.ToLower(it.GetProductId())
			comment := strings.TrimSpace(it.GetComment())
			switch {
			case !isUUID(id):
				return invalid("商品のIDが正しくありません")
			case seen[id]:
				return invalid("同じ商品が2回入っています: " + id)
			case !lengthBetween(comment, 0, 100):
				return invalid("商品を勧める理由は100文字までです")
			}
			seen[id] = true
			s.Items = append(s.Items, item{ProductID: id, Comment: comment})
		}
		sections[i] = s
	}
	if len(seen) > maxFeatureProducts {
		return invalid("1つの特集の商品は60点までです")
	}
	f.Sections, err = json.Marshal(sections)
	return err
}

func readTime(t *timestamppb.Timestamp) (pgtype.Timestamptz, error) {
	if t == nil {
		return pgtype.Timestamptz{}, nil
	}
	if err := t.CheckValid(); err != nil {
		return pgtype.Timestamptz{}, invalid("時刻が正しくありません")
	}
	return pgtype.Timestamptz{Time: t.AsTime(), Valid: true}, nil
}

func toTime(t pgtype.Timestamptz) *timestamppb.Timestamp {
	if !t.Valid {
		return nil
	}
	return timestamppb.New(t.Time)
}

// checkProducts は、入れた商品がすべてあり、公開する特集には見せられる商品が足りているかを確かめる。
func checkProducts(f *catalogv1.Feature) error {
	visible := 0
	for _, p := range f.GetProducts() {
		if p.GetShopId() == "" {
			return invalid("商品が見つかりません: " + p.GetProductId())
		}
		if p.GetVisible() {
			visible++
		}
	}
	open := f.GetState() == catalogv1.FeatureState_FEATURE_STATE_RUNNING || f.GetState() == catalogv1.FeatureState_FEATURE_STATE_SCHEDULED
	if open && visible < minPublishedProducts {
		return refused(fmt.Sprintf("公開する特集には、販売中の商品が%d点以上要ります。いまは%d点です", minPublishedProducts, visible))
	}
	return nil
}

func recordFeature(ctx context.Context, tx pgx.Tx, f *catalogv1.Feature, action string) error {
	ids := make([]string, len(f.GetProducts()))
	for i, p := range f.GetProducts() {
		ids[i] = p.GetProductId()
	}
	return audit.Record(ctx, tx, audit.Entry{Action: action, Target: f.GetId(), Detail: map[string]any{
		"title": f.GetContent().GetTitle(), "state": featureStates[f.GetState()], "revision": f.GetRevision(), "product_ids": ids,
	}})
}

type featureProducts map[string]store.ListFeatureProductsRow

func productsOf(ctx context.Context, q *store.Queries, features []store.Feature) (featureProducts, error) {
	var ids []string
	for _, f := range features {
		sections, err := sectionsOf(f)
		if err != nil {
			return nil, err
		}
		for _, s := range sections {
			for _, it := range s.GetItems() {
				ids = append(ids, it.GetProductId())
			}
		}
	}
	rows, err := q.ListFeatureProducts(ctx, ids)
	if err != nil {
		return nil, err
	}
	res := featureProducts{}
	for _, r := range rows {
		res[r.ID] = r
	}
	return res, nil
}

func sectionsOf(f store.Feature) ([]*catalogv1.FeatureSection, error) {
	var in []section
	if err := json.Unmarshal(f.Sections, &in); err != nil {
		return nil, fmt.Errorf("catalog: 特集 %s の段: %w", f.ID, err)
	}
	res := make([]*catalogv1.FeatureSection, len(in))
	for i, s := range in {
		res[i] = &catalogv1.FeatureSection{Heading: s.Heading, Text: s.Text}
		for _, it := range s.Items {
			res[i].Items = append(res[i].Items, &catalogv1.FeatureItem{ProductId: it.ProductID, Comment: it.Comment})
		}
	}
	return res, nil
}

func load(ctx context.Context, q *store.Queries, f store.Feature) (*catalogv1.Feature, error) {
	products, err := productsOf(ctx, q, []store.Feature{f})
	if err != nil {
		return nil, err
	}
	return toFeature(f, products)
}

func toFeature(f store.Feature, products featureProducts) (*catalogv1.Feature, error) {
	sections, err := sectionsOf(f)
	if err != nil {
		return nil, err
	}
	res := &catalogv1.Feature{
		Id: f.ID, State: stateOf(f, time.Now()), Revision: f.Revision, CreatedAt: timestamppb.New(f.CreatedAt), UpdatedAt: timestamppb.New(f.UpdatedAt),
		Content: &catalogv1.FeatureContent{
			Title: f.Title, Lead: f.Lead, ImageUrl: f.ImageUrl, Sections: sections, StartsAt: toTime(f.StartsAt), EndsAt: toTime(f.EndsAt), Priority: f.Priority,
		},
	}
	for _, s := range sections {
		for _, it := range s.GetItems() {
			p := products[it.GetProductId()]
			res.Products = append(res.Products, &catalogv1.FeatureProduct{ProductId: it.GetProductId(), ShopId: p.ShopID, Name: p.Name, ImageUrl: p.ImageUrl, Visible: p.Visible})
		}
	}
	return res, nil
}

// toPublicFeature は、お客さまに見せられる商品だけを残す。
func toPublicFeature(f store.Feature, products featureProducts) (*catalogv1.PublicFeature, error) {
	sections, err := sectionsOf(f)
	if err != nil {
		return nil, err
	}
	res := &catalogv1.PublicFeature{Summary: &catalogv1.FeatureSummary{Id: f.ID, Title: f.Title, Lead: f.Lead, EndsAt: toTime(f.EndsAt)}}
	var images []string
	for _, s := range sections {
		var items []*catalogv1.FeatureItem
		for _, it := range s.GetItems() {
			p := products[it.GetProductId()]
			if !p.Visible {
				continue
			}
			items = append(items, it)
			if p.ImageUrl != "" && len(images) < summaryImages {
				images = append(images, p.ImageUrl)
			}
		}
		if len(items) > 0 {
			s.Items = items
			res.Sections = append(res.Sections, s)
		}
	}
	if f.ImageUrl != "" {
		images = []string{f.ImageUrl}
	}
	res.Summary.ImageUrls = images
	return res, nil
}
