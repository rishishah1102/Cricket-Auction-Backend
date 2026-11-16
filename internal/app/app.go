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
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/activity"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auction"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auth"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/user"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/logx"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mail"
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

	mailer, err := mail.FromConfig(cfg.Mail, log)
	if err != nil {
		cctx, ccancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer ccancel()
		cleanup(cctx)
		return nil, nil, err
	}

	userSvc := user.NewService(db, cfg.CloudinaryHost)
	issuer := auth.NewIssuer(cfg.JWTSecret)
	authSvc := auth.NewService(db, userSvc, issuer, mailer, cfg.OTPSecret)
	requireAuth := auth.RequireAuth(issuer)

	// Each module appends its Indexes() here.
	var specs []mongox.IndexSpec
	specs = append(specs, user.Indexes()...)
	specs = append(specs, auth.Indexes()...)
	specs = append(specs, activity.Indexes()...)
	specs = append(specs, auction.Indexes()...)
	activityRepo := activity.NewRepo(db)

	// TeamPurseSyncer, MemberPlayerEnsurer, Cascader, TeamChecker and TeamNames
	// are left nil: the auction module no-ops them until Tasks 9-10 provide them.
	auctionMod := auction.NewModule(auction.Deps{
		Client: client, DB: db, Users: userSvc, Activity: activityRepo,
	}, requireAuth)
	authSvc.SetSignInHook(auctionMod.Service)
	idxCtx, idxCancel := context.WithTimeout(logx.With(ctx, log), 30*time.Second)
	defer idxCancel()
	if err := mongox.EnsureIndexes(idxCtx, db, specs...); err != nil {
		cctx, ccancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer ccancel()
		cleanup(cctx)
		return nil, nil, fmt.Errorf("ensure indexes: %w", err)
	}

	router := httpx.NewRouter(httpx.Deps{
		Log: log,
		Cfg: cfg,
		Modules: []httpx.RouteRegistrar{
			auth.NewRoutes(authSvc),
			user.NewRoutes(userSvc, requireAuth, auth.UserID),
			auctionMod,
		},
		Ready: func(ctx context.Context) error {
			pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			return client.Ping(pctx, nil)
		},
	})
	return router, cleanup, nil
}
