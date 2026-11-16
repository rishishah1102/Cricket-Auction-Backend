// Package mongox holds the MongoDB connection and helpers shared by modules.
package mongox

import (
	"context"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
	"go.uber.org/zap"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/logx"
)

const appName = "cric-auction"

// Connect opens a client with the platform pool settings and verifies it with
// a ping. The ping is retried (with a short backoff) until ctx expires, because
// serverSelectionTimeout also bounds connection checkout and a cold start can
// exceed it once. Driver errors are wrapped as-is; callers should not assume
// they are free of host details, but the URI itself is never added by us.
func Connect(ctx context.Context, uri string) (*mongo.Client, error) {
	opts := options.Client().
		ApplyURI(uri).
		SetMaxPoolSize(20).
		SetMinPoolSize(0).
		SetServerSelectionTimeout(5 * time.Second).
		SetRetryWrites(true).
		SetAppName(appName)

	client, err := mongo.Connect(opts)
	if err != nil {
		return nil, fmt.Errorf("mongo connect: %w", err)
	}

	log := logx.From(ctx)
	backoff := 500 * time.Millisecond
	var pingErr error
	for attempt := 1; ; attempt++ {
		if pingErr = client.Ping(ctx, readpref.Primary()); pingErr == nil {
			return client, nil
		}
		log.Warn("mongo ping failed", zap.Int("attempt", attempt), zap.Error(pingErr))
		if ctx.Err() != nil {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(backoff):
		}
		if ctx.Err() != nil {
			break
		}
		backoff = time.Second
	}
	dctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = client.Disconnect(dctx)
	return nil, fmt.Errorf("mongo ping: %w", pingErr)
}
