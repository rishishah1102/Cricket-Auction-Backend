package auth

import (
	"context"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.uber.org/zap"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/user"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/logx"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mail"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
)

// Indexes lists the indexes the auth collections need.
func Indexes() []mongox.IndexSpec {
	return []mongox.IndexSpec{
		{Collection: otpCollection, Models: []mongo.IndexModel{
			{Keys: bson.D{{Key: "email", Value: 1}}, Options: options.Index().SetUnique(true)},
			{Keys: bson.D{{Key: "expiresAt", Value: 1}}, Options: options.Index().SetExpireAfterSeconds(0)},
		}},
		{Collection: sessionCollection, Models: []mongo.IndexModel{
			{Keys: bson.D{{Key: "tokenHash", Value: 1}}, Options: options.Index().SetUnique(true)},
			{Keys: bson.D{{Key: "userId", Value: 1}}},
			{Keys: bson.D{{Key: "expiresAt", Value: 1}}, Options: options.Index().SetExpireAfterSeconds(0)},
		}},
	}
}

// Service ties OTPs, users, sessions and tokens together.
type Service struct {
	otp      *otpStore
	sessions *sessionStore
	users    *user.Service
	issuer   *Issuer
	mailer   mail.Mailer
	hook     SignInHook
}

func NewService(db *mongo.Database, users *user.Service, issuer *Issuer, mailer mail.Mailer, otpSecret []byte) *Service {
	return &Service{
		otp:      newOTPStore(db, otpSecret),
		sessions: newSessionStore(db),
		users:    users,
		issuer:   issuer,
		mailer:   mailer,
	}
}

// SetSignInHook installs the hook that runs after each sign-in (nil disables).
func (s *Service) SetSignInHook(h SignInHook) { s.hook = h }

func normalize(email string) (string, error) {
	e, err := user.NormalizeEmail(email)
	if err != nil {
		return "", apperr.Validation(map[string]string{"email": "must be a valid email"})
	}
	return e, nil
}

// RequestOTP emails a fresh sign-in code.
func (s *Service) RequestOTP(ctx context.Context, email string) error {
	email, err := normalize(email)
	if err != nil {
		return err
	}
	code, err := s.otp.issue(ctx, email, mongox.Now())
	if err != nil {
		return err
	}
	mctx, cancel := context.WithTimeout(ctx, mail.SendTimeout)
	defer cancel()
	if err := s.mailer.Send(mctx, mail.OTPMessage(email, code)); err != nil {
		s.otp.reopenCooldown(ctx, email)
		return apperr.Upstream("Email", err)
	}
	logx.From(ctx).Info("otp requested", logx.Email("email", email))
	return nil
}

// Verify checks the code and signs the user in, creating the account on first use.
func (s *Service) Verify(ctx context.Context, email, code, ua, ip string) (Result, error) {
	email, err := normalize(email)
	if err != nil {
		return Result{}, err
	}
	now := mongox.Now()
	if err := s.otp.check(ctx, email, code, now); err != nil {
		return Result{}, err
	}
	u, isNew, err := s.users.FindOrCreate(ctx, email)
	if err != nil {
		return Result{}, err
	}
	res, err := s.startSession(ctx, u, ua, ip, now)
	if err != nil {
		return Result{}, err
	}
	res.IsNew = isNew
	s.runHook(ctx, u)
	logx.From(ctx).Info("otp verified", logx.Email("email", email), zap.Bool("isNew", isNew))
	return res, nil
}

// Refresh rotates a refresh token into a new access/refresh pair.
func (s *Service) Refresh(ctx context.Context, token, ua, ip string) (Result, error) {
	now := mongox.Now()
	old, err := s.sessions.rotate(ctx, token, now)
	if err != nil {
		return Result{}, err
	}
	u, err := s.users.Get(ctx, old.UserID)
	if err != nil {
		if apperr.As(err).Code == apperr.NotFoundCode {
			return Result{}, apperr.Unauthenticated(apperr.UnauthenticatedCode)
		}
		return Result{}, err
	}
	res, err := s.startSession(ctx, u, ua, ip, now)
	if err != nil {
		return Result{}, err
	}
	// A concurrent reuse detection may have revoked every session of this user
	// after our rotate; if so the new session must not survive.
	if s.sessions.reuseDetected(ctx, old.ID) {
		if err := s.sessions.revoke(ctx, res.RefreshToken); err != nil {
			return Result{}, err
		}
		return Result{}, apperr.Unauthenticated(apperr.UnauthenticatedCode)
	}
	return res, nil
}

// Logout revokes the session behind token. Unknown tokens are not an error.
func (s *Service) Logout(ctx context.Context, token string) error {
	return s.sessions.revoke(ctx, token)
}

func (s *Service) startSession(ctx context.Context, u user.User, ua, ip string, now time.Time) (Result, error) {
	sess, refresh, err := s.sessions.create(ctx, u.ID, ua, ip, now)
	if err != nil {
		return Result{}, err
	}
	access, exp, err := s.issuer.Issue(u.ID, sess.ID)
	if err != nil {
		return Result{}, apperr.Internal(err)
	}
	return Result{AccessToken: access, RefreshToken: refresh, ExpiresAt: exp, User: u}, nil
}

func (s *Service) runHook(ctx context.Context, u user.User) {
	if s.hook == nil {
		return
	}
	if err := s.hook.OnSignIn(ctx, u.ID, u.Email); err != nil {
		logx.From(ctx).Error("sign-in hook failed", logx.Email("email", u.Email), zap.Error(err))
	}
}
