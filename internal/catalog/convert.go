package catalog

import (
	catalogv1 "github.com/tsutsumi389/nakamise-contracts/gen/go/nakamise/catalog/v1"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/tsutsumi389/nakamise-catalog/internal/store"
)

var statusNames = map[catalogv1.ProductStatus]string{
	catalogv1.ProductStatus_PRODUCT_STATUS_UNSPECIFIED: "",
	catalogv1.ProductStatus_PRODUCT_STATUS_DRAFT:       statusDraft,
	catalogv1.ProductStatus_PRODUCT_STATUS_IN_REVIEW:   statusInReview,
	catalogv1.ProductStatus_PRODUCT_STATUS_PUBLISHED:   statusPublished,
	catalogv1.ProductStatus_PRODUCT_STATUS_STOPPED:     statusStopped,
	catalogv1.ProductStatus_PRODUCT_STATUS_ARCHIVED:    statusArchived,
}

var taxNames = map[catalogv1.TaxCategory]string{
	catalogv1.TaxCategory_TAX_CATEGORY_STANDARD: "standard",
	catalogv1.TaxCategory_TAX_CATEGORY_REDUCED:  "reduced",
}

func keyOf[K comparable](m map[K]string, v string) (key K) {
	for k, name := range m {
		if name == v {
			return k
		}
	}
	return key
}

func toContent(p store.Product) *catalogv1.ProductContent {
	return &catalogv1.ProductContent{
		Name: p.Name, Description: p.Description, CategoryId: p.CategoryID, ImageUrls: p.ImageUrls,
		TaxCategory: keyOf(taxNames, p.TaxCategory), Options: toOptions(p.Options),
	}
}

func toSkus(skus []store.Sku) []*catalogv1.Sku {
	res := make([]*catalogv1.Sku, len(skus))
	for i, s := range skus {
		res[i] = &catalogv1.Sku{Id: s.ID, Code: s.Code, Name: s.Name, PriceYen: s.PriceYen, Active: s.Active}
	}
	return res
}

func toProduct(p store.Product, skus []store.Sku) *catalogv1.Product {
	return &catalogv1.Product{
		Id: p.ID, ShopId: p.ShopID, Status: keyOf(statusNames, p.Status), StatusReason: p.StatusReason,
		Content: toContent(p), Skus: toSkus(skus), CreatedAt: timestamppb.New(p.CreatedAt),
	}
}

func toPublic(p store.Product, skus []store.Sku) *catalogv1.PublicProduct {
	res := &catalogv1.PublicProduct{Id: p.ID, ShopId: p.ShopID, Content: toContent(p)}
	for _, s := range toSkus(skus) {
		if s.GetActive() {
			res.Skus = append(res.Skus, s)
		}
	}
	return res
}
