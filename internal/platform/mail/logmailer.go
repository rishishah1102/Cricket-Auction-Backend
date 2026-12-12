package mail

import (
	"context"
	"strings"

	"go.uber.org/zap"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/logx"
)

type logMailer struct{ l *zap.Logger }

// NewLog is for development only: it logs the email text, so an OTP appears
// in the log. It must never be used outside APP_ENV=development.
func NewLog(l *zap.Logger) Mailer { return &logMailer{l: l} }

func (m *logMailer) Send(_ context.Context, msg Message) error {
	// Sign-in codes keep the "otp email" message that dev tooling greps for.
	what := "email"
	if strings.HasSuffix(msg.Subject, "is your Cric Auction code") {
		what = "otp email"
	}
	m.l.Info(what, logx.Email("to", msg.To), zap.String("subject", msg.Subject), zap.String("text", msg.Text))
	return nil
}
