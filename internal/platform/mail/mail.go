// Package mail sends transactional email through Brevo, SMTP or, in
// development, a logger.
package mail

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"go.uber.org/zap"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/config"
)

// SendTimeout bounds every outbound mail call.
const SendTimeout = 10 * time.Second

// Message is a single outbound email.
type Message struct {
	To      string
	Subject string
	HTML    string
	Text    string
}

// Mailer delivers a Message.
type Mailer interface {
	Send(ctx context.Context, m Message) error
}

// FromConfig builds the Mailer selected by cfg.Provider.
func FromConfig(cfg config.MailConfig, l *zap.Logger) (Mailer, error) {
	switch cfg.Provider {
	case "brevo":
		return NewBrevo(cfg.BrevoAPIKey, cfg.From, cfg.FromName, &http.Client{Timeout: SendTimeout}), nil
	case "smtp":
		return NewSMTP(cfg.SMTPHost, cfg.SMTPPort, cfg.SMTPUser, cfg.SMTPPass, cfg.From, cfg.FromName), nil
	case "log":
		return NewLog(l), nil
	default:
		return nil, fmt.Errorf("unknown mail provider %q", cfg.Provider)
	}
}
