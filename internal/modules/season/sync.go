package season

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.uber.org/zap"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/cricbuzz"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/logx"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
)

const (
	collState = "season_state"

	TriggerCron   = "cron"
	TriggerLazy   = "lazy"
	TriggerTicker = "ticker"

	dueAfter          = 3*time.Hour + 30*time.Minute // a fixture is due this long after it starts
	syncGap           = 30 * time.Minute             // between two tries of one fixture, and two lazy kicks
	maxSyncAttempts   = 6
	maxRecheckTries   = 12 // attempts ceiling for the correction re-check (6 + 6)
	maxCandidates     = 100
	maxReportNotes    = 10
	defaultMaxPerRun  = 5
	defaultRunBudget  = 25 * time.Second
	shutdownWait      = 4 * time.Second
	stateWriteTimeout = 5 * time.Second
	quotaNote         = "Cricbuzz monthly limit reached"
	syncWriteDeadline = 75 * time.Second
)

// ErrRunning means a background sync of the auction is already in flight.
var ErrRunning = errors.New("season: a background sync is running")

// ErrStopping means the syncer is shutting down.
var ErrStopping = errors.New("season: sync is shutting down")

// Report is the outcome of one sync run.
type Report struct {
	Processed      int      `json:"processed" bson:"processed"`
	Applied        int      `json:"applied" bson:"applied"`
	Corrected      int      `json:"corrected" bson:"corrected"`
	Pending        int      `json:"pending" bson:"pending"`
	Remaining      int      `json:"remaining" bson:"remaining"`
	Notes          []string `json:"notes" bson:"notes"`
	QuotaExhausted bool     `json:"quotaExhausted" bson:"quotaExhausted"`
}

func (r *Report) note(s string) {
	if len(r.Notes) < maxReportNotes {
		r.Notes = append(r.Notes, s)
	}
}

func (r *Report) merge(o Report) {
	r.Processed += o.Processed
	r.Applied += o.Applied
	r.Corrected += o.Corrected
	r.Pending += o.Pending
	r.QuotaExhausted = r.QuotaExhausted || o.QuotaExhausted
	for _, n := range o.Notes {
		r.note(n)
	}
}

// SyncState is an auction's sync bookkeeping (collection season_state, _id = auction id).
type SyncState struct {
	ID          bson.ObjectID `bson:"_id" json:"-"`
	LastSyncAt  *time.Time    `bson:"lastSyncAt,omitempty" json:"lastSyncAt"`
	LastTrigger string        `bson:"lastTrigger,omitempty" json:"lastTrigger"`
	LastReport  *Report       `bson:"lastReport,omitempty" json:"lastReport"`
	NextDueAt   *time.Time    `bson:"nextDueAt,omitempty" json:"nextDueAt"`
}

// ---- repo ----

type dueKind int

const (
	dueMatch   dueKind = iota // (a) a scheduled fixture whose match should be over
	dueRecheck                // (b) the one correction re-check of a scored fixture
	dueNow                    // (c) an admin's Sync now: any started, unscored fixture, no waiting
)

func dueFilter(kind dueKind, now time.Time) bson.D {
	gate := bson.D{{Key: "$or", Value: bson.A{
		bson.D{{Key: "lastSyncAt", Value: nil}},
		bson.D{{Key: "lastSyncAt", Value: bson.D{{Key: "$lte", Value: now.Add(-syncGap)}}}},
	}}}
	free := bson.D{{Key: "$or", Value: bson.A{
		bson.D{{Key: "lease", Value: nil}},
		bson.D{{Key: "lease.until", Value: bson.D{{Key: "$lt", Value: now}}}},
	}}}
	f := bson.D{{Key: "cricbuzzMatchId", Value: bson.D{{Key: "$gt", Value: 0}}}}
	if kind == dueNow {
		// No 3.5 h wait, retry gap or attempt cap: an incomplete card is
		// cached for 30 min, so pressing again spends no extra calls.
		f = append(bson.D{{Key: "status", Value: FixtureScheduled}}, f...)
		f = append(f, bson.E{Key: "startsAt", Value: bson.D{{Key: "$lte", Value: now}}})
		return append(f, free...)
	}
	if kind == dueMatch {
		f = append(bson.D{{Key: "status", Value: FixtureScheduled}}, f...)
		f = append(f,
			bson.E{Key: "startsAt", Value: bson.D{{Key: "$lte", Value: now.Add(-dueAfter)}}},
			bson.E{Key: "syncAttempts", Value: bson.D{{Key: "$lt", Value: maxSyncAttempts}}})
	} else {
		f = append(bson.D{{Key: "status", Value: FixtureScored}}, f...)
		f = append(f,
			bson.E{Key: "source", Value: bson.D{{Key: "$in", Value: bson.A{SourceCricbuzz, SourceMixed}}}},
			bson.E{Key: "rechecked", Value: false},
			bson.E{Key: "recheckAt", Value: bson.D{{Key: "$lte", Value: now}}},
			bson.E{Key: "syncAttempts", Value: bson.D{{Key: "$lt", Value: maxRecheckTries}}})
	}
	return append(f, bson.E{Key: "$and", Value: bson.A{gate, free}})
}

type candidate struct {
	ID        bson.ObjectID `bson:"_id"`
	AuctionID bson.ObjectID `bson:"auctionId"`
	StartsAt  time.Time     `bson:"startsAt"`
	kind      dueKind
}

// dueFixtures lists due fixtures (one auction, or every auction when nil),
// oldest start first.
func (r *repo) dueFixtures(ctx context.Context, auctionID *bson.ObjectID, now time.Time, admin bool) ([]candidate, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	var out []candidate
	kinds := []dueKind{dueMatch, dueRecheck}
	if admin {
		kinds[0] = dueNow
	}
	for _, kind := range kinds {
		filter := dueFilter(kind, now)
		if auctionID != nil {
			filter = append(bson.D{{Key: "auctionId", Value: *auctionID}}, filter...)
		}
		cur, err := r.fixtures.Find(ctx, filter, options.Find().
			SetSort(bson.D{{Key: "startsAt", Value: 1}}).SetLimit(maxCandidates).
			SetProjection(bson.D{{Key: "_id", Value: 1}, {Key: "auctionId", Value: 1}, {Key: "startsAt", Value: 1}}))
		if err != nil {
			return nil, err
		}
		var part []candidate
		if err := cur.All(ctx, &part); err != nil {
			return nil, err
		}
		for i := range part {
			part[i].kind = kind
		}
		out = append(out, part...)
	}
	// merge the two sorted lists: first scores, then re-checks
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && candBefore(out[j], out[j-1]); j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	if len(out) > maxCandidates {
		out = out[:maxCandidates]
	}
	return out, nil
}

// candBefore orders first scores ahead of re-checks, so a capped run spends
// quota on a match nobody has seen yet; then oldest start first.
func candBefore(a, b candidate) bool {
	if a.kind != b.kind {
		return a.kind != dueRecheck
	}
	return a.StartsAt.Before(b.StartsAt)
}

// acquireDue takes a fixture's lease only while it is still due, and returns
// the fixture as it now stands. A miss (not due, or leased) is not an error.
func (r *repo) acquireDue(ctx context.Context, c candidate, ttl time.Duration, by string) (Fixture, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	now := mongox.Now()
	filter := append(bson.D{{Key: "_id", Value: c.ID}}, dueFilter(c.kind, now)...)
	var f Fixture
	err := r.fixtures.FindOneAndUpdate(ctx, filter,
		bson.D{{Key: "$set", Value: bson.D{{Key: "lease", Value: Lease{Until: now.Add(ttl), By: by}}}}},
		options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&f)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return Fixture{}, false, nil
	}
	if err != nil {
		return Fixture{}, false, err
	}
	return f, true, nil
}

// noteSync records a sync attempt's outcome while the lease is still ours.
// An attempt bumps syncAttempts; a quota stop touches neither the attempts
// nor lastSyncAt.
func (r *repo) noteSync(ctx context.Context, fixtureID bson.ObjectID, by string, note string, attempt bool, extra bson.D) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	now := mongox.Now()
	set := append(bson.D{{Key: "syncNote", Value: note}, {Key: "updatedAt", Value: now}}, extra...)
	if note != quotaNote {
		set = append(set, bson.E{Key: "lastSyncAt", Value: now})
	}
	upd := bson.D{{Key: "$set", Value: set}}
	if attempt {
		upd = append(upd, bson.E{Key: "$inc", Value: bson.D{{Key: "syncAttempts", Value: 1}}})
	}
	_, err := r.fixtures.UpdateOne(ctx, bson.D{{Key: "_id", Value: fixtureID}, {Key: "lease.by", Value: by}}, upd)
	return err
}

func (r *repo) getState(ctx context.Context, auctionID bson.ObjectID) (SyncState, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	var st SyncState
	err := r.state.FindOne(ctx, bson.D{{Key: "_id", Value: auctionID}}).Decode(&st)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return SyncState{ID: auctionID}, nil
	}
	return st, err
}

func (r *repo) setState(ctx context.Context, auctionID bson.ObjectID, set bson.D) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	now := mongox.Now()
	set = append(set, bson.E{Key: "updatedAt", Value: now})
	_, err := r.state.UpdateOne(ctx, bson.D{{Key: "_id", Value: auctionID}},
		bson.D{{Key: "$set", Value: set}, {Key: "$setOnInsert", Value: bson.D{{Key: "createdAt", Value: now}}}},
		options.UpdateOne().SetUpsert(true))
	return err
}

// nextDue is the earliest time one of the auction's pending fixtures becomes
// due, or nil when nothing is pending.
func (r *repo) nextDue(ctx context.Context, auctionID bson.ObjectID) (*time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	cur, err := r.fixtures.Find(ctx, bson.D{{Key: "auctionId", Value: auctionID}, {Key: "cricbuzzMatchId", Value: bson.D{{Key: "$gt", Value: 0}}},
		{Key: "$or", Value: bson.A{
			bson.D{{Key: "status", Value: FixtureScheduled}, {Key: "syncAttempts", Value: bson.D{{Key: "$lt", Value: maxSyncAttempts}}}},
			bson.D{{Key: "status", Value: FixtureScored}, {Key: "rechecked", Value: false}, {Key: "recheckAt", Value: bson.D{{Key: "$exists", Value: true}}},
				{Key: "source", Value: bson.D{{Key: "$in", Value: bson.A{SourceCricbuzz, SourceMixed}}}},
				{Key: "syncAttempts", Value: bson.D{{Key: "$lt", Value: maxRecheckTries}}}},
		}}},
		options.Find().SetProjection(bson.D{{Key: "status", Value: 1}, {Key: "startsAt", Value: 1}, {Key: "recheckAt", Value: 1}, {Key: "lastSyncAt", Value: 1}}))
	if err != nil {
		return nil, err
	}
	var fs []Fixture
	if err := cur.All(ctx, &fs); err != nil {
		return nil, err
	}
	var best *time.Time
	for _, f := range fs {
		t := f.StartsAt.Add(dueAfter)
		if f.Status == FixtureScored && f.RecheckAt != nil {
			t = *f.RecheckAt
		}
		if f.LastSyncAt != nil && f.LastSyncAt.Add(syncGap).After(t) {
			t = f.LastSyncAt.Add(syncGap)
		}
		if best == nil || t.Before(*best) {
			tt := t
			best = &tt
		}
	}
	return best, nil
}

// RefreshNextDue recomputes the auction's nextDueAt (best effort, logged).
func (s *Service) RefreshNextDue(ctx context.Context, auctionID bson.ObjectID) {
	next, err := s.repo.nextDue(ctx, auctionID)
	if err == nil {
		err = s.repo.setState(ctx, auctionID, bson.D{{Key: "nextDueAt", Value: next}})
	}
	if err != nil {
		logx.From(ctx).Warn("season: refresh next due", zap.String("auctionId", auctionID.Hex()), zap.Error(err))
	}
}

// SyncStatus returns the stored sync state of an auction.
func (s *Service) SyncStatus(ctx context.Context, auctionID bson.ObjectID) (SyncState, error) {
	st, err := s.repo.getState(ctx, auctionID)
	if err != nil {
		return SyncState{}, internalErr(err)
	}
	return st, nil
}

// ---- syncer ----

// SyncDeps are the syncer's dependencies. Ctx is the app root context: the
// syncer and everything it starts stop when it is cancelled or on Shutdown.
type SyncDeps struct {
	Ctx context.Context
	Svc *Service
	Log *zap.Logger
}

// SyncOptions tune the syncer.
type SyncOptions struct {
	Every     time.Duration // ticker period; 0 = no ticker
	LeaseTTL  time.Duration
	MaxPerRun int           // fixtures leased per run (default 5)
	Budget    time.Duration // time after which no new fixture starts (default 25s)
}

type flight struct {
	done chan struct{}
	kick bool
	rep  Report
	err  error
}

// Syncer owns all background sync work: the optional ticker, lazy kicks and
// inline runs. Every goroutine is tracked and stops with the root context.
type Syncer struct {
	svc  *Service
	o    SyncOptions
	log  *zap.Logger
	root context.Context
	stop context.CancelFunc

	mu      sync.Mutex
	closed  bool
	flights map[bson.ObjectID]*flight
	busy    map[bson.ObjectID]int
	wg      sync.WaitGroup
}

// NewSyncer builds the syncer; call Start to run the ticker.
func NewSyncer(d SyncDeps, o SyncOptions) *Syncer {
	if o.MaxPerRun <= 0 {
		o.MaxPerRun = defaultMaxPerRun
	}
	if o.Budget <= 0 {
		o.Budget = defaultRunBudget
	}
	if o.LeaseTTL <= 0 {
		o.LeaseTTL = d.Svc.leaseTTL
	}
	root, stop := context.WithCancel(logx.With(d.Ctx, d.Log))
	return &Syncer{svc: d.Svc, o: o, log: d.Log, root: root, stop: stop,
		flights: map[bson.ObjectID]*flight{}, busy: map[bson.ObjectID]int{}}
}

// Start runs the in-process ticker when Every > 0.
func (s *Syncer) Start(ctx context.Context) {
	if s.o.Every <= 0 {
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.wg.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.wg.Done()
		t := time.NewTicker(s.o.Every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-s.root.Done():
				return
			case <-t.C:
				s.guarded("ticker", func() {
					if _, err := s.SyncDue(s.root, TriggerTicker); err != nil && !errors.Is(err, ErrStopping) {
						s.log.Warn("season: ticker sync", zap.Error(err))
					}
				})
			}
		}
	}()
	s.log.Info("season sync ticker started", zap.Duration("every", s.o.Every))
}

func (s *Syncer) guarded(what string, fn func()) {
	defer func() {
		if r := recover(); r != nil {
			s.log.Error("season: sync panic", zap.String("in", what), zap.Any("panic", r))
		}
	}()
	fn()
}

// track registers one unit of work; the returned func must be called once.
func (s *Syncer) track() (func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, ErrStopping
	}
	s.wg.Add(1)
	return s.wg.Done, nil
}

// runCtx is the context of a run started by a request: it keeps the
// request's values but not its cancellation (a shared or client-dropped run
// still finishes), and stops with the syncer.
func (s *Syncer) runCtx(req context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(req))
	stop := context.AfterFunc(s.root, cancel)
	return ctx, func() { stop(); cancel() }
}

func (s *Syncer) begin(aid bson.ObjectID, kick bool) (fl *flight, owner bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, false, ErrStopping
	}
	if fl, ok := s.flights[aid]; ok {
		return fl, false, nil
	}
	fl = &flight{done: make(chan struct{}), kick: kick}
	s.flights[aid] = fl
	s.wg.Add(1)
	return fl, true, nil
}

func (s *Syncer) end(aid bson.ObjectID, fl *flight, rep Report, err error) {
	s.mu.Lock()
	delete(s.flights, aid)
	s.mu.Unlock()
	fl.rep, fl.err = rep, err
	close(fl.done)
	s.wg.Done()
}

// Running reports whether the auction is being synced right now.
func (s *Syncer) Running(aid bson.ObjectID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.flights[aid]
	return ok || s.busy[aid] > 0
}

// SyncAuction syncs one auction's due fixtures inline. A concurrent call
// shares the running call's result, or gets ErrRunning when the running
// call is a background kick.
func (s *Syncer) SyncAuction(ctx context.Context, aid bson.ObjectID, trigger string) (Report, error) {
	fl, owner, err := s.begin(aid, false)
	if err != nil {
		return Report{}, err
	}
	if !owner {
		if fl.kick {
			return Report{}, ErrRunning
		}
		select {
		case <-fl.done:
			return fl.rep, fl.err
		case <-ctx.Done():
			return Report{}, ctx.Err()
		}
	}
	rctx, release := s.runCtx(ctx)
	defer release()
	rep, err := s.syncAuction(rctx, aid, trigger)
	s.end(aid, fl, rep, err)
	return rep, err
}

// Kick starts a background sync of the auction unless one is running.
func (s *Syncer) Kick(aid bson.ObjectID) {
	fl, owner, err := s.begin(aid, true)
	if err != nil || !owner {
		return
	}
	go func() {
		var (
			rep  Report
			rerr error
		)
		defer func() {
			if r := recover(); r != nil {
				s.log.Error("season: sync panic", zap.String("in", "kick"), zap.Any("panic", r))
				rerr = fmt.Errorf("panic: %v", r)
			}
			s.end(aid, fl, rep, rerr)
		}()
		rep, rerr = s.syncAuction(s.root, aid, TriggerLazy)
		if rerr != nil && !errors.Is(rerr, context.Canceled) {
			s.log.Warn("season: lazy sync", zap.String("auctionId", aid.Hex()), zap.Error(rerr))
		}
	}()
}

// MaybeKick kicks a background sync when the auction has something due and
// has not synced for 30 minutes. It never waits for the sync.
func (s *Syncer) MaybeKick(ctx context.Context, aid bson.ObjectID) {
	// A read never waits long on this check.
	ctx, cancel := context.WithTimeout(ctx, kickCheckTimeout)
	defer cancel()
	st, err := s.svc.repo.getState(ctx, aid)
	if err != nil {
		logx.From(ctx).Debug("season: read sync state", zap.Error(err))
		return
	}
	now := mongox.Now()
	if st.NextDueAt == nil || st.NextDueAt.After(now) {
		return
	}
	if st.LastSyncAt != nil && st.LastSyncAt.After(now.Add(-syncGap)) {
		return
	}
	s.Kick(aid)
}

// kickCheckTimeout caps the lazy check a read waits for.
const kickCheckTimeout = time.Second

// Shutdown cancels all sync work and waits for it (at most 4 s).
func (s *Syncer) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.stop()
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	t := time.NewTimer(shutdownWait)
	defer t.Stop()
	select {
	case <-done:
		s.log.Info("season sync stopped")
		return nil
	case <-t.C:
		return errors.New("season sync did not stop in time")
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Syncer) enabled() bool { return s.svc.cb != nil && s.svc.cb.Enabled() }

func (s *Syncer) syncAuction(ctx context.Context, aid bson.ObjectID, trigger string) (Report, error) {
	rep := Report{Notes: []string{}}
	if !s.enabled() {
		rep.note("Cricbuzz is not set up on this server.")
		return rep, nil
	}
	cands, err := s.svc.repo.dueFixtures(ctx, &aid, mongox.Now(), trigger == TriggerAdmin)
	if err != nil {
		return rep, internalErr(err)
	}
	total, _ := s.process(ctx, trigger, cands)
	s.finish(ctx, aid, trigger, total)
	return total, nil
}

// SyncDue syncs due fixtures of every auction inline (cron and ticker).
func (s *Syncer) SyncDue(ctx context.Context, trigger string) (Report, error) {
	done, err := s.track()
	if err != nil {
		return Report{}, err
	}
	defer done()
	rctx, release := s.runCtx(ctx)
	defer release()
	rep := Report{Notes: []string{}}
	if !s.enabled() {
		rep.note("Cricbuzz is not set up on this server.")
		return rep, nil
	}
	cands, err := s.svc.repo.dueFixtures(rctx, nil, mongox.Now(), false)
	if err != nil {
		return rep, internalErr(err)
	}
	total, per := s.process(rctx, trigger, cands)
	for aid, r := range per {
		s.finish(rctx, aid, trigger, *r)
	}
	return total, nil
}

// finish stores the auction's sync state after a run.
func (s *Syncer) finish(ctx context.Context, aid bson.ObjectID, trigger string, rep Report) {
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stateWriteTimeout)
	defer cancel()
	next, err := s.svc.repo.nextDue(wctx, aid)
	if err == nil {
		err = s.svc.repo.setState(wctx, aid, bson.D{
			{Key: "lastSyncAt", Value: mongox.Now()}, {Key: "lastTrigger", Value: trigger},
			{Key: "lastReport", Value: rep}, {Key: "nextDueAt", Value: next},
		})
	}
	if err != nil {
		logx.From(ctx).Warn("season: write sync state", zap.String("auctionId", aid.Hex()), zap.Error(err))
	}
}

func (s *Syncer) setBusy(aid bson.ObjectID, d int) {
	s.mu.Lock()
	s.busy[aid] += d
	if s.busy[aid] <= 0 {
		delete(s.busy, aid)
	}
	s.mu.Unlock()
}

// process works through the candidates in order, stopping at the per-run
// cap, the time budget or an exhausted quota. It returns the total report
// and one report per auction.
func (s *Syncer) process(ctx context.Context, trigger string, cands []candidate) (Report, map[bson.ObjectID]*Report) {
	total := Report{Notes: []string{}}
	per := map[bson.ObjectID]*Report{}
	start := time.Now()
	var longest time.Duration // the slowest fixture so far: do not start one that would overrun the budget
	for i, c := range cands {
		if ctx.Err() != nil {
			break
		}
		if total.Processed >= s.o.MaxPerRun || time.Since(start)+longest >= s.o.Budget || total.QuotaExhausted {
			total.Remaining = len(cands) - i
			break
		}
		r := per[c.AuctionID]
		if r == nil {
			r = &Report{Notes: []string{}}
			per[c.AuctionID] = r
		}
		one := Report{Notes: []string{}}
		began := time.Now()
		s.setBusy(c.AuctionID, 1)
		s.syncOne(ctx, c, trigger, &one)
		s.setBusy(c.AuctionID, -1)
		if d := time.Since(began); one.Processed > 0 && d > longest {
			longest = d
		}
		r.merge(one)
		total.merge(one)
	}
	return total, per
}

// syncOne runs one fixture through lease, scorecard and apply.
func (s *Syncer) syncOne(ctx context.Context, c candidate, trigger string, rep *Report) {
	svc := s.svc
	by := leaseOwner(trigger)
	f, ok, err := svc.repo.acquireDue(ctx, c, s.o.LeaseTTL, by)
	if err != nil {
		if ctx.Err() == nil {
			logx.From(ctx).Warn("season: acquire lease", zap.Error(err))
		}
		return
	}
	if !ok {
		return // leased elsewhere or no longer due
	}
	rep.Processed++
	defer func() {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), leaseReleaseWait)
		defer cancel()
		if err := svc.repo.releaseLease(rctx, f.ID, by); err != nil {
			logx.From(ctx).Warn("season: release fixture lease", zap.Error(err))
		}
	}()
	label := fmt.Sprintf("Fixture %d", f.Number)
	note := func(msg string, attempt bool, extra bson.D) {
		nctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), opTimeout)
		defer cancel()
		if err := svc.repo.noteSync(nctx, f.ID, by, msg, attempt, extra); err != nil {
			logx.From(ctx).Warn("season: note sync", zap.Error(err))
		}
	}

	force := false
	if c.kind == dueRecheck {
		// A shared card another auction re-fetched after our recheck time is
		// already the re-check: reuse it instead of spending a call.
		cached, have, err := svc.cachedScorecard(ctx, f.CricbuzzMatchID)
		if err != nil {
			if ctx.Err() == nil {
				logx.From(ctx).Warn("season: read cached scorecard", zap.Error(err))
			}
			return
		}
		force = !have || f.RecheckAt == nil || cached.FetchedAt.Before(*f.RecheckAt)
	}
	card, _, err := svc.getScorecard(ctx, f.CricbuzzMatchID, force)
	if err != nil {
		switch {
		case ctx.Err() != nil:
			return // shutting down: the lease expires and the next run redoes it
		case errors.Is(err, cricbuzz.ErrQuota):
			note(quotaNote, false, nil)
			rep.QuotaExhausted = true
			rep.note(quotaNote)
		default:
			msg := "Cricbuzz error: " + errMessage(cricbuzzErr(ctx, svc.meter, err))
			note(msg, true, nil)
			rep.Pending++
			rep.note(label + ": " + msg)
		}
		return
	}
	if !card.Complete {
		status := card.Card.Status
		if status == "" {
			status = "no result yet"
		}
		note("in progress: "+status, c.kind != dueNow, nil)
		rep.Pending++
		if c.kind == dueNow {
			rep.note(f.Title + ": not finished yet")
		}
		return
	}
	if c.kind == dueRecheck && card.Hash == f.ScorecardHash {
		note("", false, bson.D{{Key: "rechecked", Value: true}})
		return
	}
	res, err := svc.ingestCard(ctx, bson.ObjectID{}, f, card,
		IngestOptions{Apply: true, Trigger: trigger, Recheck: c.kind == dueRecheck}, by)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		msg := "Apply failed: " + errMessage(err)
		note(msg, true, nil)
		rep.Pending++
		rep.note(label + ": " + msg)
		return
	}
	if c.kind == dueRecheck {
		if res.Changed {
			rep.Corrected++
		}
	} else {
		rep.Applied++
	}
}

func errMessage(err error) string {
	msg := apperr.As(err).Message
	if len(msg) > 120 {
		msg = msg[:120]
	}
	return msg
}
