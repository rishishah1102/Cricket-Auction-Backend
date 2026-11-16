package mongox

import (
	"context"
	"fmt"

	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.uber.org/zap"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/logx"
)

// IndexSpec lists the indexes one collection needs.
type IndexSpec struct {
	Collection string
	Models     []mongo.IndexModel
}

// EnsureIndexes creates every index in specs. It is idempotent: existing
// identical indexes are left alone.
func EnsureIndexes(ctx context.Context, db *mongo.Database, specs ...IndexSpec) error {
	log := logx.From(ctx)
	for _, s := range specs {
		if len(s.Models) == 0 {
			continue
		}
		names, err := db.Collection(s.Collection).Indexes().CreateMany(ctx, s.Models)
		if err != nil {
			return fmt.Errorf("ensure indexes on %s: %w", s.Collection, err)
		}
		log.Info("indexes ensured", zap.String("collection", s.Collection), zap.Int("indexes", len(names)))
	}
	return nil
}
