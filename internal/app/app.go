// Package app wires modules together. It is the only place they are constructed.
package app

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.uber.org/zap"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/config"
	httpx "github.com/rishishah1102/Cricket-Auction-Backend/internal/http"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/activity"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auction"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auth"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/player"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/team"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/user"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/workspace"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/logx"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mail"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
)

// latePlayers breaks the auction <-> player construction cycle: auction needs
// the player service as its Ensurer/Cascader, the player service needs auction.
type latePlayers struct{ svc *player.Service }

func (l *latePlayers) EnsureForMember(ctx context.Context, auctionID bson.ObjectID, u user.User) error {
	return l.svc.EnsureForMember(ctx, auctionID, u)
}

func (l *latePlayers) DeleteByAuction(ctx context.Context, auctionID bson.ObjectID) error {
	return l.svc.DeleteByAuction(ctx, auctionID)
}

// squadAdapter exposes the player service as the team module's SquadReader.
type squadAdapter struct{ p *latePlayers }

func (a squadAdapter) ListByTeam(ctx context.Context, auctionID, teamID bson.ObjectID) ([]team.PlayerSummary, error) {
	ps, err := a.p.svc.ListByTeam(ctx, auctionID, teamID)
	if err != nil {
		return nil, err
	}
	out := make([]team.PlayerSummary, len(ps))
	for i, p := range ps {
		out[i] = team.PlayerSummary{ID: p.ID, Number: p.Number, Name: p.Name, Role: p.Role,
			Overseas: p.Overseas, Price: p.Price, PhotoURL: p.PhotoURL}
	}
	return out, nil
}

// cascaders runs each cascade in order with the same (transaction) context.
type cascaders []auction.Cascader

func (cs cascaders) DeleteByAuction(ctx context.Context, auctionID bson.ObjectID) error {
	for _, c := range cs {
		if err := c.DeleteByAuction(ctx, auctionID); err != nil {
			return err
		}
	}
	return nil
}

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

	players := &latePlayers{}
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
	specs = append(specs, team.Indexes()...)
	specs = append(specs, player.Indexes()...)
	activityRepo := activity.NewRepo(db)

	teamSvc := team.NewService(team.Deps{
		Client: client, DB: db, Users: userSvc, Activity: activityRepo,
		Squads: squadAdapter{players},
	})
	auctionMod := auction.NewModule(auction.Deps{
		Client: client, DB: db, Users: userSvc, Activity: activityRepo,
		PurseSyncer: teamSvc, Teams: teamSvc, TeamNames: teamSvc,
		Ensurer: players, Cascader: cascaders{players, teamSvc},
	}, requireAuth)
	teamSvc.Bind(auctionMod.Service, auctionMod.Members)
	playerSvc := player.NewService(player.Deps{
		Client: client, DB: db, Auctions: auctionMod.Service, Users: userSvc, Activity: activityRepo,
		Squad: teamSvc,
	})
	players.svc = playerSvc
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
			team.NewRoutes(teamSvc, auctionMod.Scoped),
			player.NewRoutes(playerSvc, auctionMod.Scoped),
			workspace.NewRoutes(workspace.NewService(workspace.Deps{
				Auctions: auctionMod.Service, Teams: teamSvc, Members: auctionMod.Members,
				Activity: activityRepo, Players: playerSvc,
			}), auctionMod.Scoped),
		},
		Ready: func(ctx context.Context) error {
			pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			return client.Ping(pctx, nil)
		},
	})
	return router, cleanup, nil
}
