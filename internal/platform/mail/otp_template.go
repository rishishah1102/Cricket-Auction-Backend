package mail

import (
	"html"
	"strings"
)

// OTPMessage builds the sign-in code email.
func OTPMessage(to, code string) Message {
	c := html.EscapeString(code)
	text := strings.Join([]string{
		"Your Cric Auction code is " + code + ".",
		"",
		"It expires in 10 minutes. If you did not ask for it, you can ignore this email.",
	}, "\n")

	htmlBody := `<!doctype html><html><body style="margin:0;padding:0;background:#0b1622;">` +
		`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" style="background:#0b1622;padding:32px 16px;">` +
		`<tr><td align="center">` +
		`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" style="max-width:420px;">` +
		`<tr><td style="font-family:-apple-system,Segoe UI,Roboto,Helvetica,Arial,sans-serif;font-size:20px;font-weight:700;color:#ffffff;padding-bottom:20px;">` +
		`🏏 Cric Auction</td></tr>` +
		`<tr><td style="font-family:-apple-system,Segoe UI,Roboto,Helvetica,Arial,sans-serif;font-size:15px;color:#c9d4e0;padding-bottom:16px;">` +
		`Use this code to sign in:</td></tr>` +
		`<tr><td style="font-family:ui-monospace,SFMono-Regular,Menlo,Consolas,'Courier New',monospace;font-size:36px;font-weight:700;letter-spacing:8px;color:#f4e76a;padding-bottom:16px;">` +
		c + `</td></tr>` +
		`<tr><td style="font-family:-apple-system,Segoe UI,Roboto,Helvetica,Arial,sans-serif;font-size:13px;color:#8fa1b5;">` +
		`This code expires in 10 minutes. If you did not ask for it, you can ignore this email.</td></tr>` +
		`</table></td></tr></table></body></html>`

	return Message{
		To:      to,
		Subject: code + " is your Cric Auction code",
		HTML:    htmlBody,
		Text:    text,
	}
}
