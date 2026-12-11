package player

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/mail"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auction"
	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/cricket"
)

const (
	maxTextAnswer = 500
	maxLongAnswer = 2000
	maxEmail      = 254
)

// ErrEmailTaken is the field message for a duplicate email in an auction.
const ErrEmailTaken = "This email is already registered for this auction."

var phoneRe = regexp.MustCompile(`^\+?[0-9 ()-]{6,20}$`)

// NormEmail lower-cases and checks an email address.
func NormEmail(s string) (string, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || len(s) > maxEmail {
		return s, false
	}
	a, err := mail.ParseAddress(s)
	if err != nil || a.Address != s || !strings.Contains(s[strings.LastIndex(s, "@")+1:], ".") {
		return s, false
	}
	return s, true
}

// empty reports a missing answer: nil, blank text or an empty list.
func empty(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(x) == ""
	case []any:
		return len(x) == 0
	case []string:
		return len(x) == 0
	}
	return false
}

// checkValue normalises one answer for q, or returns a message.
func checkValue(q auction.Question, v any) (any, string) {
	str := func() (string, bool) { s, ok := v.(string); return strings.TrimSpace(s), ok }
	switch q.Type {
	case auction.QText, auction.QLong:
		s, ok := str()
		limit := maxTextAnswer
		if q.Type == auction.QLong {
			limit = maxLongAnswer
		}
		if !ok || utf8.RuneCountInString(s) > limit {
			return nil, fmt.Sprintf("must be text of at most %d characters", limit)
		}
		return s, ""
	case auction.QPhone:
		s, ok := str()
		if !ok || !phoneRe.MatchString(s) {
			return nil, "must be a phone number"
		}
		return s, ""
	case auction.QDate:
		s, ok := str()
		if _, err := time.Parse("2006-01-02", s); !ok || err != nil {
			return nil, "must be a date (YYYY-MM-DD)"
		}
		return s, ""
	case auction.QNumber:
		var f float64
		switch x := v.(type) {
		case float64:
			f = x
		case json.Number:
			n, err := x.Float64()
			if err != nil {
				return nil, "must be a number"
			}
			f = n
		case string:
			var n json.Number = json.Number(strings.TrimSpace(x))
			g, err := n.Float64()
			if err != nil {
				return nil, "must be a number"
			}
			f = g
		default:
			return nil, "must be a number"
		}
		if math.IsNaN(f) || math.IsInf(f, 0) || math.Abs(f) > 1e12 {
			return nil, "must be a number"
		}
		return f, ""
	case auction.QChoice:
		s, ok := str()
		for _, o := range q.Options {
			if ok && strings.EqualFold(o, s) {
				return o, ""
			}
		}
		return nil, "must be one of the options"
	case auction.QMulti:
		list, ok := v.([]any)
		if !ok {
			return nil, "must be a list of options"
		}
		out := []string{}
		seen := map[string]bool{}
		for _, it := range list {
			s, _ := it.(string)
			hit := ""
			for _, o := range q.Options {
				if strings.EqualFold(o, strings.TrimSpace(s)) {
					hit = o
				}
			}
			if hit == "" {
				return nil, "must only contain the options"
			}
			if !seen[hit] {
				out = append(out, hit)
			}
			seen[hit] = true
		}
		return out, ""
	}
	return nil, "is not a question on this form"
}

// CheckAnswers validates answers to the form's custom questions (built-in
// questions travel in the player's own fields). With partial (an edit) only
// the given keys are checked and a nil value clears that answer; otherwise
// every required question must be answered. Errors are keyed answers.<id>.
func CheckAnswers(form auction.Form, in map[string]any, partial bool) (map[string]any, map[string]string) {
	byID := map[string]auction.Question{}
	for _, q := range form.Questions {
		if !q.Builtin() {
			byID[q.ID] = q
		}
	}
	out := map[string]any{}
	fields := map[string]string{}
	for id, v := range in {
		key := "answers." + id
		q, ok := byID[id]
		if !ok {
			if len(id) > 40 {
				key = "answers"
			}
			fields[key] = "is not a question on this form"
			continue
		}
		if empty(v) {
			if q.Required {
				fields[key] = "is required"
			} else if partial {
				out[id] = nil
			}
			continue
		}
		nv, msg := checkValue(q, v)
		if msg != "" {
			fields[key] = msg
			continue
		}
		out[id] = nv
	}
	if !partial {
		for id, q := range byID {
			if _, ok := out[id]; !ok && q.Required && fields["answers."+id] == "" {
				fields["answers."+id] = "is required"
			}
		}
	}
	return out, fields
}

// HasAnswers reports whether any player of the auction answered qid.
func (s *Service) HasAnswers(ctx context.Context, auctionID bson.ObjectID, qid string) (bool, error) {
	n, err := s.repo.c.CountDocuments(ctx, bson.D{
		{Key: "auctionId", Value: auctionID},
		{Key: "answers." + qid, Value: bson.D{{Key: "$exists", Value: true}}},
	})
	return n > 0, err
}

// BuildRegistered turns a public form submission (answers keyed by question
// id, built-in questions included) into a player for auction a. Field errors
// are keyed by question id: "email" for the built-in email, answers.<id>
// for custom questions.
func (s *Service) BuildRegistered(a auction.Auction, in map[string]any) (Player, map[string]string) {
	form := a.RegForm()
	fields := map[string]string{}
	custom := map[string]any{}
	p := Player{AuctionID: a.ID, BasePrice: a.Rules.BasePrice}
	text := func(v any) string { t, _ := v.(string); return strings.TrimSpace(t) }
	byID := map[string]auction.Question{}
	for _, q := range form.Questions {
		byID[q.ID] = q
	}
	for id, v := range in {
		q, ok := byID[id]
		if !ok || !q.Builtin() {
			custom[id] = v
			continue
		}
		switch q.Type {
		case auction.QName:
			p.Name = text(v)
		case auction.QEmail:
			p.Email = text(v)
		case auction.QRole:
			if t := text(v); t != "" {
				r, ok := cricket.ParseRole(t)
				if !ok {
					fields["role"] = "must be one of the options"
				}
				p.Role = r
			}
		case auction.QPhoto:
			p.PhotoURL = text(v)
		}
	}
	if !validName(p.Name) {
		fields["name"] = "must be 2 to 100 characters"
	}
	var ok bool
	if p.Email, ok = NormEmail(p.Email); !ok {
		fields["email"] = "must be a valid email address"
	}
	byType := func(t string) (auction.Question, bool) {
		for _, q := range form.Questions {
			if q.Type == t {
				return q, true
			}
		}
		return auction.Question{}, false
	}
	if q, has := byType(auction.QRole); has && q.Required && p.Role == "" && fields["role"] == "" {
		fields["role"] = "is required"
	}
	if q, has := byType(auction.QPhoto); has && q.Required && p.PhotoURL == "" {
		fields["photo"] = "is required"
	} else if p.PhotoURL != "" && !s.media.Valid(p.PhotoURL) {
		fields["photo"] = s.media.Message()
	}
	if _, has := byType(auction.QPhoto); !has {
		p.PhotoURL = ""
	}
	answers, af := CheckAnswers(form, custom, false)
	for k, v := range af {
		fields[k] = v
	}
	if len(answers) > 0 {
		p.Answers = answers
	}
	return p, fields
}

// EmailTaken reports whether a player of the auction already has email.
func (s *Service) EmailTaken(ctx context.Context, auctionID bson.ObjectID, email string) bool {
	return s.emailTaken(ctx, auctionID, email)
}
