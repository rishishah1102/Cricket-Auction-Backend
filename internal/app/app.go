// Package app wires modules together. It is the only place they are constructed.
package app

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"go.uber.org/zap"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/config"
	httpx "github.com/rishishah1102/Cricket-Auction-Backend/internal/http"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/logx"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
)

// Build constructs the dependency graph and returns the handler plus a cleanup
// that releases external connections.
func Build(ctx context.Context, cfg config.Config, log *zap.Logger) (http.Handler, func(context.Context), error) {
	connCtx, cancel := context.WithTimeout(logx.With(ctx, log), 10*time.Second)
	defer cancel()

	client, err := mongox.Connect(connCtx, cfg.MongoURI)
	if err != nil {
		return nil, nil, err
	}
	db := client.Database(cfg.DBName)
	log.Info("mongo connected", logx.URI("mongo", cfg.MongoURI), zap.String("db", cfg.DBName))

	cleanup := func(ctx context.Context) {
		if err := client.Disconnect(ctx); err != nil {
			log.Error("mongo disconnect", zap.Error(err))
		}
	}

	// Each module appends its Indexes() here, e.g. specs = append(specs, auth.Indexes()...).
	var specs []mongox.IndexSpec
	if err := mongox.EnsureIndexes(connCtx, db, specs...); err != nil {
		cleanup(context.Background())
		return nil, nil, fmt.Errorf("ensure indexes: %w", err)
	}

	router := httpx.NewRouter(httpx.Deps{
		Log: log,
		Cfg: cfg,
		Ready: func(ctx context.Context) error {
			pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			return client.Ping(pctx, nil)
		},
	})
	return router, cleanup, nil
}
