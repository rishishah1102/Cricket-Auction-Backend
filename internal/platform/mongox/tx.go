package mongox

import (
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"
)

const (
	txBudget        = 15 * time.Second
	txMaxAttempts   = 3 // whole-transaction runs on TransientTransactionError
	txCommitRetries = 3 // extra commit attempts on UnknownTransactionCommitResult
	txAbortBudget   = 2 * time.Second
)

// WithTx runs fn inside a transaction with majority write concern. fn may run
// more than once (transient transaction errors rerun the whole transaction),
// so it must be idempotent. fn's error is returned unchanged; the transaction
// is aborted when fn fails.
//
// Unlike the driver's Session.WithTransaction, every step (including the
// commit retries) is bounded by ctx and by a 15 s cap, so a flaky link cannot
// hold the caller for the driver's internal ~120 s retry window. When the
// commit outcome stays unknown the commit error is returned; callers that
// care must treat it as "may have committed" and reload.
func WithTx(ctx context.Context, c *mongo.Client, fn func(ctx context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, txBudget)
	defer cancel()
	sess, err := c.StartSession()
	if err != nil {
		return err
	}
	defer sess.EndSession(context.WithoutCancel(ctx))

	txOpts := options.Transaction().SetWriteConcern(writeconcern.Majority())
	for attempt := 1; ; attempt++ {
		if err := sess.StartTransaction(txOpts); err != nil {
			return err
		}
		if err := fn(mongo.NewSessionContext(ctx, sess)); err != nil {
			abort(ctx, sess)
			if attempt < txMaxAttempts && ctx.Err() == nil && hasLabel(err, "TransientTransactionError") {
				continue
			}
			return err
		}
		if err := ctx.Err(); err != nil {
			// Commit cannot succeed in time; abort is safe before any commit attempt.
			abort(ctx, sess)
			return err
		}

		// Commit; a TransientTransactionError breaks out to rerun the whole
		// transaction, everything else returns.
		for retry := 0; ; retry++ {
			err := sess.CommitTransaction(ctx)
			if err == nil {
				return nil
			}
			if ctx.Err() != nil {
				return err
			}
			if retry < txCommitRetries && hasLabel(err, "UnknownTransactionCommitResult") {
				continue
			}
			if attempt < txMaxAttempts && hasLabel(err, "TransientTransactionError") {
				break
			}
			return err
		}
	}
}

// abort ends the running transaction on a short budget that survives an
// expired caller context. Never called after a commit attempt.
func abort(ctx context.Context, sess *mongo.Session) {
	actx, c := context.WithTimeout(context.WithoutCancel(ctx), txAbortBudget)
	defer c()
	_ = sess.AbortTransaction(actx)
}

func hasLabel(err error, label string) bool {
	var le interface{ HasErrorLabel(string) bool }
	return errors.As(err, &le) && le.HasErrorLabel(label)
}
