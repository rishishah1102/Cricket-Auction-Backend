package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/joho/godotenv"
	"go.uber.org/zap"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/app"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/config"
	httpx "github.com/rishishah1102/Cricket-Auction-Backend/internal/http"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/logx"
)

func main() {
	if os.Getenv("APP_ENV") != "production" {
		_ = godotenv.Load() // .env is optional; real environment variables win
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load(os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	log, err := logx.New(cfg.Env, cfg.LogLevel)
	if err != nil {
		fmt.Fprintln(os.Stderr, "logger:", err)
		os.Exit(1)
	}

	zap.ReplaceGlobals(log) // safety net: logx.From falls back to the app logger
	if cfg.Env == "production" && len(cfg.CORSOrigins) == 0 {
		log.Warn("CORS_ORIGINS is empty in production; browser clients will be blocked")
	}

	handler, drain, cleanup, err := app.Build(ctx, cfg, log)
	if err != nil {
		log.Error("build app failed", zap.Error(err))
		_ = log.Sync()
		os.Exit(1)
	}

	srv := httpx.NewServer(":"+cfg.Port, handler)
	errCh := make(chan error, 1)
	go func() {
		log.Info("server listening", zap.String("port", cfg.Port), zap.String("env", cfg.Env))
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	exitCode := 0
	select {
	case <-ctx.Done():
		stop() // restore default signal handling so a second Ctrl+C force-quits
		log.Info("shutdown signal received")
	case err := <-errCh:
		log.Error("server failed", zap.Error(err))
		exitCode = 1
	}

	// The live hub drains next to the HTTP server: websockets are hijacked,
	// so srv.Shutdown does not wait for them, and closing them right away
	// sends clients to the new instance instead of leaving two rooms running
	// one auction during a rolling deploy.
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		drain(context.Background())
	}()
	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutCtx); err != nil {
		log.Error("server shutdown", zap.Error(err))
	}
	<-drained
	cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cleanCancel()
	cleanup(cleanCtx)
	log.Info("shutdown complete")
	_ = log.Sync()
	if exitCode != 0 {
		os.Exit(exitCode)
	}
}
