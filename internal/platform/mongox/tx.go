package mongox

import (
	"context"
	"time"

	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"
)

// WithTx runs fn inside a transaction with majority write concern. fn may run
// more than once (the driver retries transient transaction errors), so it must
// be idempotent. fn's error is returned unchanged; the transaction is aborted
// when fn fails. The one exception is the driver's own transaction-timeout
// error, which is returned as the driver produces it.
func WithTx(ctx context.Context, c *mongo.Client, fn func(ctx context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	sess, err := c.StartSession()
	if err != nil {
		return err
	}
	defer sess.EndSession(context.Background())

	txOpts := options.Transaction().SetWriteConcern(writeconcern.Majority())
	_, err = sess.WithTransaction(ctx, func(sc context.Context) (any, error) {
		return nil, fn(sc)
	}, txOpts)
	return err
}
