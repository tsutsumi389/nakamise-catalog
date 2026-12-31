// server は catalog を起動する。
package main

import (
	"net/http"

	"connectrpc.com/connect"
	"github.com/tsutsumi389/nakamise-contracts/gen/go/nakamise/catalog/v1/catalogv1connect"
	"github.com/tsutsumi389/nakamise-service-kit/app"
	"github.com/tsutsumi389/nakamise-service-kit/event"

	"github.com/tsutsumi389/nakamise-catalog/db"
	"github.com/tsutsumi389/nakamise-catalog/internal/catalog"
)

func main() {
	app.Main("catalog", db.Migrations(), setup)
}

// setup はAPIとイベントの処理を組み立てる。
func setup(a *app.App) error {
	h := &catalog.Handler{DB: a.DB, Outbox: event.NewOutbox(a.Name)}
	a.Server.Handle(func(opts ...connect.HandlerOption) (string, http.Handler) {
		return catalogv1connect.NewCatalogServiceHandler(h, opts...)
	})
	a.Server.Handle(func(opts ...connect.HandlerOption) (string, http.Handler) {
		return catalogv1connect.NewFeatureServiceHandler(&catalog.FeatureHandler{DB: a.DB}, opts...)
	})
	a.Server.Handle(func(opts ...connect.HandlerOption) (string, http.Handler) {
		return catalogv1connect.NewImageTestServiceHandler(&catalog.ImageTestHandler{Handler: h}, opts...)
	})
	sub := event.NewSubscriber(a.Name, a.DB, a.JS, a.Log)
	catalog.Subscribe(sub)
	a.Go(sub.Run)
	return nil
}
