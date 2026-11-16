package mail

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
)

const brevoURL = "https://api.brevo.com/v3/smtp/email"

type brevo struct {
	apiKey, from, fromName string
	hc                     *http.Client
}

// NewBrevo sends through the Brevo transactional HTTPS API.
func NewBrevo(apiKey, from, fromName string, hc *http.Client) Mailer {
	if hc == nil {
		hc = &http.Client{Timeout: SendTimeout}
	}
	return &brevo{apiKey: apiKey, from: from, fromName: fromName, hc: hc}
}

type brevoAddr struct {
	Email string `json:"email"`
	Name  string `json:"name,omitempty"`
}

type brevoBody struct {
	Sender      brevoAddr   `json:"sender"`
	To          []brevoAddr `json:"to"`
	Subject     string      `json:"subject"`
	HTMLContent string      `json:"htmlContent"`
	TextContent string      `json:"textContent"`
}

func (b *brevo) Send(ctx context.Context, m Message) error {
	ctx, cancel := context.WithTimeout(ctx, SendTimeout)
	defer cancel()

	payload, err := json.Marshal(brevoBody{
		Sender:      brevoAddr{Email: b.from, Name: b.fromName},
		To:          []brevoAddr{{Email: m.To}},
		Subject:     m.Subject,
		HTMLContent: m.HTML,
		TextContent: m.Text,
	})
	if err != nil {
		return apperr.Internal(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, brevoURL, bytes.NewReader(payload))
	if err != nil {
		return apperr.Internal(err)
	}
	req.Header.Set("api-key", b.apiKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := b.hc.Do(req)
	if err != nil {
		return apperr.Upstream("email", fmt.Errorf("brevo request: %w", err))
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return apperr.Upstream("email", fmt.Errorf("brevo status %d", resp.StatusCode))
	}
	return nil
}
