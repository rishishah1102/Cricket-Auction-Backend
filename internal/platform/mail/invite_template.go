package mail

import (
	"html"
	"strings"
)

// Invite describes an auction invite email.
type Invite struct {
	Auction string // auction name
	Inviter string // who sent it; may be empty
	Role    string // admin, owner or viewer
	Team    string // team name for an owner; may be empty
	Link    string // where the button goes
}

func (in Invite) roleText() string {
	switch in.Role {
	case "admin":
		return "an admin"
	case "owner":
		if in.Team != "" {
			return "the owner of " + in.Team
		}
		return "a team owner"
	default:
		return "a viewer"
	}
}

// InviteMessage builds the "you were invited to an auction" email.
func InviteMessage(to string, in Invite) Message {
	who := in.Inviter
	if who == "" {
		who = "An admin"
	}
	lead := who + " invited you to " + in.Auction + " as " + in.roleText() + "."
	text := strings.Join([]string{
		lead,
		"",
		"Sign in with this email address to join: " + in.Link,
		"",
		"If you were not expecting this, you can ignore this email.",
	}, "\n")

	font := `font-family:-apple-system,Segoe UI,Roboto,Helvetica,Arial,sans-serif;`
	htmlBody := `<!doctype html><html><body style="margin:0;padding:0;background:#0b1622;">` +
		`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" style="background:#0b1622;padding:32px 16px;">` +
		`<tr><td align="center">` +
		`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" style="max-width:440px;">` +
		`<tr><td style="` + font + `font-size:20px;font-weight:700;color:#ffffff;padding-bottom:20px;">🏏 Cric Auction</td></tr>` +
		`<tr><td style="` + font + `font-size:13px;letter-spacing:2px;text-transform:uppercase;color:#8fa1b5;padding-bottom:6px;">You're invited</td></tr>` +
		`<tr><td style="` + font + `font-size:24px;font-weight:700;color:#f4e76a;padding-bottom:14px;">` + html.EscapeString(in.Auction) + `</td></tr>` +
		`<tr><td style="` + font + `font-size:15px;line-height:1.5;color:#c9d4e0;padding-bottom:24px;">` + html.EscapeString(lead) + `</td></tr>` +
		`<tr><td style="padding-bottom:24px;"><a href="` + html.EscapeString(in.Link) + `" style="` + font +
		`display:inline-block;background:#f4e76a;color:#0b1622;font-size:15px;font-weight:700;text-decoration:none;padding:12px 22px;border-radius:10px;">Join the auction</a></td></tr>` +
		`<tr><td style="` + font + `font-size:13px;line-height:1.5;color:#8fa1b5;">Sign in with ` + html.EscapeString(to) +
		` to join. If you were not expecting this, you can ignore this email.</td></tr>` +
		`</table></td></tr></table></body></html>`

	return Message{
		To:      to,
		Subject: "You're invited to " + in.Auction + " on Cric Auction",
		HTML:    htmlBody,
		Text:    text,
	}
}
