// Package app wires modules together. It is the only place they are constructed.
package app

import (
	"context"
	"net/http"

	"go.uber.org/zap"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/config"
	httpx "github.com/rishishah1102/Cricket-Auction-Backend/internal/http"
)

// Build constructs the dependency graph and returns the handler plus a cleanup
// that releases external connections.
func Build(ctx context.Context, cfg config.Config, log *zap.Logger) (http.Handler, func(context.Context), error) {
	cleanup := func(context.Context) {}
	router := httpx.NewRouter(httpx.Deps{
		Log:   log,
		Cfg:   cfg,
		Ready: func(context.Context) error { return nil }, // Mongo ping arrives in Task 4
	})
	return router, cleanup, nil
}
