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
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/live"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/player"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/registration"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/season"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/team"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/user"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/workspace"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/cricbuzz"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/livekit"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/logx"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mail"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/media"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/realtime"
)

// latePlayers breaks the auction <-> player construction cycle: auction needs
// the player service as its Ensurer/Cascader, the player service needs auction.
type latePlayers struct{ svc *player.Service }

func (l *latePlayers) EnsureForMember(ctx context.Context, auctionID bson.ObjectID, u user.User) error {
	return l.svc.EnsureForMember(ctx, auctionID, u)
}

func (l *latePlayers) BackfillEmail(ctx context.Context, userID bson.ObjectID, email string) error {
	return l.svc.BackfillEmail(ctx, userID, email)
}

func (l *latePlayers) DeleteByAuction(ctx context.Context, auctionID bson.ObjectID) error {
	return l.svc.DeleteByAuction(ctx, auctionID)
}

// squadAdapter exposes the player service as the team module's SquadReader.
type squadAdapter struct{ p *latePlayers }

func (a squadAdapter) ListByTeam(ctx context.Context, auctionID, teamID bson.ObjectID) ([]team.PlayerSummary, error) {
	return a.p.svc.ListByTeam(ctx, auctionID, teamID)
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

// Shutdown budgets: the hub drain runs next to main's http.Server.Shutdown,
// the Mongo disconnect after both.
const (
	syncShutdownBudget    = 5 * time.Second
	hubShutdownBudget     = 4 * time.Second
	mongoDisconnectBudget = 4 * time.Second
)

// Build constructs the dependency graph and returns the handler, a drain that
// closes the live rooms (run it first, next to the HTTP server's shutdown, so
// sockets move to a new instance at once during a deploy) and a cleanup that
// releases external connections (run it last). GET /ws goes straight to the
// realtime hub (outside gin); everything else goes to the gin engine.
func Build(ctx context.Context, cfg config.Config, log *zap.Logger) (*http.ServeMux, func(context.Context), func(context.Context), error) {
	connCtx, cancel := context.WithTimeout(logx.With(ctx, log), 10*time.Second)
	defer cancel()

	client, err := mongox.Connect(connCtx, cfg.MongoURI)
	if err != nil {
		return nil, nil, nil, err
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
		return nil, nil, nil, err
	}

	players := &latePlayers{}
	images := media.NewValidator(cfg.CloudinaryHost)
	userSvc := user.NewService(db, images)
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
	specs = append(specs, live.Indexes()...)
	specs = append(specs, season.Indexes()...)
	activityRepo := activity.NewRepo(db)

	teamSvc := team.NewService(team.Deps{
		Client: client, DB: db, Users: userSvc, Activity: activityRepo,
		Squads: squadAdapter{players}, Media: images,
	})
	auctionMod := auction.NewModule(auction.Deps{
		Client: client, DB: db, Users: userSvc, Activity: activityRepo,
		PurseSyncer: teamSvc, Teams: teamSvc, TeamNames: teamSvc,
		Ensurer: players, Cascader: cascaders{players, teamSvc, season.NewCascade(db)}, Media: images,
		Mailer: mailer, AppURL: cfg.AppURL,
	}, requireAuth)
	teamSvc.Bind(auctionMod.Service, auctionMod.Members)
	playerSvc := player.NewService(player.Deps{
		Client: client, DB: db, Auctions: auctionMod.Service, Users: userSvc, Activity: activityRepo,
		Squad: teamSvc, Media: images,
	})
	players.svc = playerSvc
	auctionMod.Service.SetAnswerChecker(playerSvc)
	authSvc.SetSignInHook(auctionMod.Service)
	idxCtx, idxCancel := context.WithTimeout(logx.With(ctx, log), 30*time.Second)
	defer idxCancel()
	if err := mongox.EnsureIndexes(idxCtx, db, specs...); err != nil {
		cctx, ccancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer ccancel()
		cleanup(cctx)
		return nil, nil, nil, fmt.Errorf("ensure indexes: %w", err)
	}

	cbMeter := season.NewMeter(db, cfg.Cricbuzz.MonthlyQuota, cfg.Cricbuzz.FixtureDir != "")
	cbClient := cricbuzz.New(cricbuzz.Options{
		APIKey: cfg.Cricbuzz.APIKey, APIHost: cfg.Cricbuzz.APIHost,
		FixtureDir: cfg.Cricbuzz.FixtureDir, FixtureDelay: cfg.Cricbuzz.FixtureDelay,
	}, cbMeter, log)
	log.Info("cricbuzz", zap.Bool("enabled", cbClient.Enabled()), zap.Bool("fixtureMode", cbClient.FixtureMode()),
		zap.Int("monthlyQuota", cfg.Cricbuzz.MonthlyQuota))

	seasonSvc := season.NewService(client, db, auctionMod.Service, userSvc, activityRepo, cbClient.FixtureMode())
	seasonSvc.BindLineups(playerSvc, teamSvc)
	playerSvc.SetFreezer(seasonSvc)
	seasonSvc.BindIngest(cbClient, cbMeter, playerSvc, cfg.Season.LeaseTTL)

	syncer := season.NewSyncer(season.SyncDeps{Ctx: ctx, Svc: seasonSvc, Log: log},
		season.SyncOptions{Every: cfg.Season.SyncEvery, LeaseTTL: cfg.Season.LeaseTTL})
	syncer.Start(ctx)

	var lkProjects []livekit.Project
	if l := cfg.LiveKit; l.Configured() {
		lkProjects = append(lkProjects, livekit.Project{Name: livekit.Primary, URL: l.URL, APIKey: l.APIKey, APISecret: l.APISecret})
	}
	if l := cfg.LiveKitFallback; l.Configured() {
		lkProjects = append(lkProjects, livekit.Project{Name: livekit.Fallback, URL: l.URL, APIKey: l.APIKey, APISecret: l.APISecret})
	}
	lk := livekit.New(lkProjects...)
	log.Info("livekit", zap.Bool("primary", lk.Has(livekit.Primary)), zap.Bool("fallback", lk.Has(livekit.Fallback)))

	hub := realtime.NewHub(log,
		live.NewFactory(live.EngineDeps{
			DB: db, Auctions: auctionMod.Service, Teams: teamSvc, Players: playerSvc, Activity: activityRepo, Log: log,
			MediaConfigured: lk.Has(livekit.Primary), MediaFallback: lk.Has(livekit.Fallback),
		}),
		live.NewAuthorizer(issuer, auctionMod.Members, userSvc),
		realtime.Options{IdleAfter: cfg.LiveRoomIdle, Origins: cfg.CORSOrigins, Dev: cfg.IsDev()},
	)
	auctionMod.Members.SetNotifier(hub)
	teamSvc.SetNotifier(hub)
	playerSvc.SetNotifier(hub)
	// Drain: the season syncer stops (it may be mid-transaction) while rooms
	// announce server.restarting and close their sockets (1001), side by side
	// and each on its own budget, all before Mongo goes away.
	drain := func(ctx context.Context) {
		done := make(chan struct{})
		go func() {
			defer close(done)
			sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), syncShutdownBudget)
			defer scancel()
			if err := syncer.Shutdown(sctx); err != nil {
				log.Error("season sync shutdown", zap.Error(err))
			}
		}()
		hctx, hcancel := context.WithTimeout(context.WithoutCancel(ctx), hubShutdownBudget)
		defer hcancel()
		if err := hub.Shutdown(hctx); err != nil {
			log.Error("live hub shutdown", zap.Error(err))
		}
		<-done
	}
	mongoCleanup := cleanup
	cleanup = func(ctx context.Context) {
		mctx, mcancel := context.WithTimeout(context.WithoutCancel(ctx), mongoDisconnectBudget)
		defer mcancel()
		mongoCleanup(mctx)
	}

	router := httpx.NewRouter(httpx.Deps{
		Log: log,
		Cfg: cfg,
		Modules: []httpx.RouteRegistrar{
			auth.NewRoutes(authSvc),
			user.NewRoutes(userSvc, requireAuth, auth.UserID),
			auctionMod,
			team.NewRoutes(teamSvc, auctionMod.Scoped),
			live.NewRoutes(hub, live.NewMediaService(live.MediaDeps{
				DB: db, LiveKit: lk, Users: userSvc, Notifier: hub, Log: log, MonthlyMinutes: cfg.LiveKitMonthlyMinutes,
			}), auctionMod.Scoped),
			player.NewRoutes(playerSvc, auctionMod.Scoped),
			registration.NewRoutes(client, auctionMod.Service, playerSvc),
			workspace.NewRoutes(workspace.NewService(workspace.Deps{
				Auctions: auctionMod.Service, Teams: teamSvc, Members: auctionMod.Members,
				Activity: activityRepo, Players: playerSvc,
			}), auctionMod.Scoped),
			season.NewRoutes(season.Deps{
				DB: db, Auctions: auctionMod.Service, Cricbuzz: cbClient, Meter: cbMeter, Service: seasonSvc,
				Syncer: syncer, CronSecret: cfg.Season.CronSecret,
			}, auctionMod.Scoped),
		},
		Ready: func(ctx context.Context) error {
			pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			return client.Ping(pctx, nil)
		},
	})
	mux := http.NewServeMux()
	mux.Handle("GET /ws", hub)
	mux.Handle("/", router)
	return mux, drain, cleanup, nil
}
