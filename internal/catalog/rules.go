// Package catalog は、店舗ごとの商品と共通のカテゴリを扱う。
package catalog

import (
	"errors"
	"net/url"
	"strings"
	"unicode/utf8"
	"uuid"

	"connectrpc.com/connect"
	catalogv1 "github.com/tsutsumi389/nakamise-contracts/gen/go/nakamise/catalog/v1"

	"github.com/tsutsumi389/nakamise-catalog/internal/store"
)

const (
	statusDraft     = "draft"
	statusInReview  = "in_review"
	statusPublished = "published"
	statusStopped   = "stopped"
	statusArchived  = "archived"

	maxSkus     = 100
	maxImages   = 20
	maxPriceYen = 100_000_000
)

func invalid(msg string) error { return connect.NewError(connect.CodeInvalidArgument, errors.New(msg)) }
func refused(msg string) error {
	return connect.NewError(connect.CodeFailedPrecondition, errors.New(msg))
}
func notFound() error {
	return connect.NewError(connect.CodeNotFound, errors.New("商品が見つかりません"))
}

func lengthBetween(s string, lo, hi int) bool {
	n := utf8.RuneCountInString(s)
	return lo <= n && n <= hi
}

func isUUID(s string) bool {
	_, err := uuid.Parse(s)
	return err == nil && len(s) == 36
}

func isImageURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Scheme == "https" && u.Host != "" && len(s) <= 2000
}

func validateContent(c *catalogv1.ProductContent) error {
	switch {
	case !lengthBetween(strings.TrimSpace(c.GetName()), 1, 200):
		return invalid("商品名は1から200文字です")
	case !lengthBetween(c.GetDescription(), 0, 10000):
		return invalid("商品の説明は10000文字までです")
	case !isUUID(c.GetCategoryId()):
		return invalid("カテゴリの指定が正しくありません")
	case len(c.GetImageUrls()) > maxImages:
		return invalid("画像は20枚までです")
	case taxNames[c.GetTaxCategory()] == "":
		return invalid("消費税の区分が必要です")
	}
	for _, s := range c.GetImageUrls() {
		if !isImageURL(s) {
			return invalid("画像は https のURLで指定してください")
		}
	}
	return nil
}

func validateSkus(skus []*catalogv1.SkuInput) error {
	if len(skus) == 0 || len(skus) > maxSkus {
		return invalid("SKUは1から100件です")
	}
	ids, codes := map[string]bool{}, map[string]bool{}
	for _, s := range skus {
		switch {
		case s.GetId() != "" && !isUUID(s.GetId()):
			return invalid("SKUのIDが正しくありません")
		case s.GetId() != "" && ids[s.GetId()]:
			return invalid("同じSKUが2回指定されています")
		case !lengthBetween(s.GetCode(), 1, 100):
			return invalid("SKUの番号は1から100文字です")
		case codes[s.GetCode()]:
			return invalid("SKUの番号が重複しています")
		case !lengthBetween(s.GetName(), 0, 200):
			return invalid("SKUの呼び名は200文字までです")
		case s.GetPriceYen() < 1 || s.GetPriceYen() > maxPriceYen:
			return invalid("価格は1円から1億円です")
		}
		ids[s.GetId()], codes[s.GetCode()] = true, true
	}
	return nil
}

// transition は、いまの状態が from のどれかのときだけ to に進める。
func transition(p *store.Product, to, reason string, from ...string) error {
	for _, f := range from {
		if p.Status == f {
			p.Status, p.StatusReason = to, reason
			return nil
		}
	}
	return refused("商品のいまの状態では、この操作はできません")
}
