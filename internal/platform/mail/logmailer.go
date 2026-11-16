package mail

import (
	"context"

	"go.uber.org/zap"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/logx"
)

type logMailer struct{ l *zap.Logger }

// NewLog is for development only: it logs the email text, so an OTP appears
// in the log. It must never be used outside APP_ENV=development.
func NewLog(l *zap.Logger) Mailer { return &logMailer{l: l} }

func (m *logMailer) Send(_ context.Context, msg Message) error {
	m.l.Info("otp email", logx.Email("to", msg.To), zap.String("text", msg.Text))
	return nil
}
