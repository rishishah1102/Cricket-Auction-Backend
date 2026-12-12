package auction

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/activity"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
)

// Question types. name, email, role and photo are built in: their answers
// live in the player's own fields, the rest in player.answers.
const (
	QName   = "name"
	QEmail  = "email"
	QRole   = "role"
	QPhoto  = "photo"
	QText   = "text"
	QLong   = "longtext"
	QNumber = "number"
	QChoice = "choice"
	QMulti  = "multi"
	QDate   = "date"
	QPhone  = "phone"
)

// Registration limits.
const (
	MaxQuestions   = 30
	maxLabel       = 120
	maxHelp        = 200
	minOptions     = 2
	maxOptions     = 20
	maxOption      = 60
	DefaultLinkCap = 200
	MaxLinkCap     = 1000
)

// Link statuses.
const (
	LinkNone    = "none"
	LinkOpen    = "open"
	LinkOff     = "off"
	LinkExpired = "expired"
	LinkFull    = "full"
	LinkStarted = "started"
)

// NotLocal is returned when a local-only feature is used on an IPL auction.
const NotLocal = "NOT_LOCAL"

// Question is one item of a registration form.
type Question struct {
	ID       string   `bson:"id" json:"id"`
	Label    string   `bson:"label" json:"label"`
	Type     string   `bson:"type" json:"type"`
	Required bool     `bson:"required" json:"required"`
	Options  []string `bson:"options,omitempty" json:"options,omitempty"`
	Help     string   `bson:"help,omitempty" json:"help,omitempty"`
}

// Builtin reports whether the answer lives in a player field, not in answers.
func (q Question) Builtin() bool {
	return q.Type == QName || q.Type == QEmail || q.Type == QRole || q.Type == QPhoto
}

// Form is the admin-built registration form of a local auction.
type Form struct {
	Questions []Question `bson:"questions" json:"questions"`
	Version   int64      `bson:"version" json:"version"`
}

// Link is the public registration link.
type Link struct {
	Token     string     `bson:"token" json:"token"`
	Enabled   bool       `bson:"enabled" json:"enabled"`
	ExpiresAt *time.Time `bson:"expiresAt,omitempty" json:"expiresAt"`
	Cap       int        `bson:"cap" json:"cap"`
	Count     int        `bson:"count" json:"count"`
}

// Registration groups the form and the link; stored on the auction.
type Registration struct {
	Form Form  `bson:"form" json:"form"`
	Link *Link `bson:"link,omitempty" json:"link"`
}

// LinkView is the admin's view of the link.
type LinkView struct {
	Token     string     `json:"token"`
	Enabled   bool       `json:"enabled"`
	ExpiresAt *time.Time `json:"expiresAt"`
	Cap       int        `json:"cap"`
	Count     int        `json:"count"`
	Status    string     `json:"status"`
}

// RegistrationView is what GET /registration returns. Link is admin-only.
type RegistrationView struct {
	Form Form      `json:"form"`
	Link *LinkView `json:"link,omitempty"`
}

// roleOptions match the player roles; cricket.ParseRole reads each of them
// (and older spellings such as "Keeper" or "All-rounder").
var roleOptions = []string{"Batter", "Bowler", "All Rounder", "Wicket-Keeper"}

// DefaultForm is the form a local auction starts with.
func DefaultForm() Form {
	return Form{Questions: []Question{
		{ID: QName, Label: "Full name", Type: QName, Required: true},
		{ID: QEmail, Label: "Email", Type: QEmail, Required: true},
		{ID: QRole, Label: "Player role", Type: QRole, Required: true, Options: roleOptions},
		{ID: QPhoto, Label: "Photo", Type: QPhoto},
	}}
}

// RegForm is the auction's registration form, or the default one.
func (a Auction) RegForm() Form {
	if a.Registration == nil || len(a.Registration.Form.Questions) == 0 {
		f := DefaultForm()
		if a.Registration != nil {
			f.Version = a.Registration.Form.Version
		}
		return f
	}
	return withRole(a.Registration.Form)
}

// withRole gives a form saved before the role became mandatory its role
// question: third, required, with the current options.
func withRole(f Form) Form {
	qs := make([]Question, 0, len(f.Questions)+1)
	role := Question{ID: QRole, Label: "Player role", Type: QRole}
	for _, q := range f.Questions {
		if q.Type == QRole {
			role = q
			continue
		}
		qs = append(qs, q)
	}
	role.Required, role.Options = true, roleOptions
	if role.Label == "Playing role" { // the old default label
		role.Label = "Player role"
	}
	at := min(2, len(qs))
	qs = append(qs[:at], append([]Question{role}, qs[at:]...)...)
	f.Questions = qs
	return f
}

// LinkStatus says whether the auction's link accepts registrations now.
func LinkStatus(a Auction, now time.Time) string {
	if a.Kind != KindLocal || a.Registration == nil || a.Registration.Link == nil || a.Registration.Link.Token == "" {
		return LinkNone
	}
	l := a.Registration.Link
	switch {
	case a.Status != StatusDraft && a.Status != StatusReady:
		return LinkStarted
	case !l.Enabled:
		return LinkOff
	case l.ExpiresAt == nil || !now.Before(*l.ExpiresAt):
		return LinkExpired
	case l.Count >= l.Cap:
		return LinkFull
	}
	return LinkOpen
}

func linkView(a Auction) *LinkView {
	if a.Registration == nil || a.Registration.Link == nil {
		return nil
	}
	l := a.Registration.Link
	return &LinkView{Token: l.Token, Enabled: l.Enabled, ExpiresAt: l.ExpiresAt, Cap: l.Cap, Count: l.Count, Status: LinkStatus(a, time.Now())}
}

func knownType(t string) bool {
	switch t {
	case QName, QEmail, QRole, QPhoto, QText, QLong, QNumber, QChoice, QMulti, QDate, QPhone:
		return true
	}
	return false
}

// reservedID reports the ids kept for the built-in questions.
func reservedID(id string) bool {
	return id == QName || id == QEmail || id == QRole || id == QPhoto
}

func newQuestionID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// ValidateForm checks next against the rules and the current form: ids of
// known questions are kept, new ones get fresh ids, name stays first and
// email second and playing role third, all required. Field errors are keyed questions.<i>.<field>.
func ValidateForm(next, cur Form) (Form, error) {
	fields := map[string]string{}
	if len(next.Questions) > MaxQuestions {
		return Form{}, apperr.Validation(map[string]string{"questions": fmt.Sprintf("must have at most %d questions", MaxQuestions)})
	}
	old := map[string]Question{}
	for _, q := range cur.Questions {
		old[q.ID] = q
	}
	seen := map[string]bool{}
	count := map[string]int{}
	out := make([]Question, 0, len(next.Questions))
	for i, q := range next.Questions {
		k := func(f string) string { return fmt.Sprintf("questions.%d.%s", i, f) }
		q.Label = strings.TrimSpace(q.Label)
		q.Help = strings.TrimSpace(q.Help)
		if !knownType(q.Type) {
			fields[k("type")] = "is not a known question type"
			continue
		}
		count[q.Type]++
		if q.Builtin() {
			q.ID = q.Type
		} else if _, ok := old[q.ID]; !ok || q.ID == "" || reservedID(q.ID) || old[q.ID].Builtin() {
			q.ID = newQuestionID()
		}
		if seen[q.ID] {
			fields[k("id")] = "is repeated"
		}
		seen[q.ID] = true
		if n := utf8.RuneCountInString(q.Label); n < 1 || n > maxLabel {
			fields[k("label")] = fmt.Sprintf("must be 1 to %d characters", maxLabel)
		}
		if utf8.RuneCountInString(q.Help) > maxHelp {
			fields[k("help")] = fmt.Sprintf("must be at most %d characters", maxHelp)
		}
		switch q.Type {
		case QName, QEmail:
			q.Required = true
			q.Options = nil
		case QRole:
			q.Required = true
			q.Options = roleOptions
		case QChoice, QMulti:
			opts := make([]string, 0, len(q.Options))
			uniq := map[string]bool{}
			for _, o := range q.Options {
				o = strings.TrimSpace(o)
				if n := utf8.RuneCountInString(o); n < 1 || n > maxOption {
					fields[k("options")] = fmt.Sprintf("each option must be 1 to %d characters", maxOption)
				} else if uniq[strings.ToLower(o)] {
					fields[k("options")] = "options must be unique"
				}
				uniq[strings.ToLower(o)] = true
				opts = append(opts, o)
			}
			if len(opts) < minOptions || len(opts) > maxOptions {
				fields[k("options")] = fmt.Sprintf("must have %d to %d options", minOptions, maxOptions)
			}
			q.Options = opts
		default:
			q.Options = nil
		}
		out = append(out, q)
	}
	if count[QName] != 1 || len(out) < 1 || out[0].Type != QName {
		fields["questions"] = "the name question must be first"
	}
	if count[QEmail] != 1 || len(out) < 2 || out[1].Type != QEmail {
		fields["questions"] = "the email question must be second"
	}
	if count[QRole] != 1 || len(out) < 3 || out[2].Type != QRole {
		fields["questions"] = "the playing role question must be third"
	}
	if count[QPhoto] > 1 {
		fields["questions"] = "photo can appear once"
	}
	if len(fields) > 0 {
		return Form{}, apperr.Validation(fields)
	}
	return Form{Questions: out, Version: cur.Version}, nil
}

// AnswerChecker reports whether any player of the auction answered qid.
type AnswerChecker interface {
	HasAnswers(ctx context.Context, auctionID bson.ObjectID, qid string) (bool, error)
}

// SetAnswerChecker wires the player service in after both are built.
func (s *Service) SetAnswerChecker(a AnswerChecker) { s.answers = a }

func notLocal() error {
	return apperr.New(http.StatusUnprocessableEntity, NotLocal, "Registration is only for local auctions.")
}

// GetRegistration returns the form, plus the link for admins.
func (s *Service) GetRegistration(ctx context.Context, auctionID bson.ObjectID, admin bool) (RegistrationView, error) {
	a, err := s.repo.get(ctx, auctionID)
	if err != nil {
		return RegistrationView{}, err
	}
	if a.Kind != KindLocal {
		return RegistrationView{}, notLocal()
	}
	v := RegistrationView{Form: a.RegForm()}
	if admin {
		v.Link = linkView(a)
	}
	return v, nil
}

// SaveForm replaces the form when version is the current form version.
func (s *Service) SaveForm(ctx context.Context, actorID, auctionID bson.ObjectID, f Form, version int64) (Form, error) {
	a, err := s.repo.get(ctx, auctionID)
	if err != nil {
		return Form{}, err
	}
	if a.Kind != KindLocal {
		return Form{}, notLocal()
	}
	cur := a.RegForm()
	if cur.Version != version {
		return Form{}, apperr.Conflict("")
	}
	next, err := ValidateForm(f, cur)
	if err != nil {
		return Form{}, err
	}
	// A question's type is fixed once anyone has answered it.
	oldType := map[string]string{}
	for _, q := range cur.Questions {
		oldType[q.ID] = q.Type
	}
	for i, q := range next.Questions {
		if t, ok := oldType[q.ID]; ok && t != q.Type && !q.Builtin() && s.answers != nil {
			has, err := s.answers.HasAnswers(ctx, auctionID, q.ID)
			if err != nil {
				return Form{}, apperr.Internal(err)
			}
			if has {
				return Form{}, apperr.Validation(map[string]string{
					fmt.Sprintf("questions.%d.type", i): "can't change: players already answered this question"})
			}
		}
	}
	next.Version = version + 1
	verFilter := bson.D{{Key: "$in", Value: bson.A{version, nil}}}
	if version > 0 {
		verFilter = bson.D{{Key: "$eq", Value: version}}
	}
	ctx2, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	res, err := s.repo.c.UpdateOne(ctx2,
		bson.D{{Key: "_id", Value: auctionID}, {Key: "registration.form.version", Value: verFilter}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "registration.form", Value: next}, {Key: "updatedAt", Value: mongox.Now()}}}})
	if err != nil {
		return Form{}, apperr.Internal(err)
	}
	if res.MatchedCount == 0 {
		return Form{}, apperr.Conflict("")
	}
	s.record(ctx, auctionID, actorID, activity.TypeRegistrationUpdated, bson.M{"what": "form"})
	return next, nil
}

func newToken() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// SetLink turns the link on or off and sets its expiry and cap. The token is
// created the first time the link is set.
func (s *Service) SetLink(ctx context.Context, actorID, auctionID bson.ObjectID, enabled bool, expiresAt *time.Time, cap int) (LinkView, error) {
	a, err := s.repo.get(ctx, auctionID)
	if err != nil {
		return LinkView{}, err
	}
	if a.Kind != KindLocal {
		return LinkView{}, notLocal()
	}
	fields := map[string]string{}
	if cap == 0 {
		cap = DefaultLinkCap
	}
	if cap < 1 || cap > MaxLinkCap {
		fields["cap"] = fmt.Sprintf("must be 1 to %d", MaxLinkCap)
	}
	if enabled && expiresAt == nil {
		fields["expiresAt"] = "is required while the link is on"
	}
	var cur Link
	if a.Registration != nil && a.Registration.Link != nil {
		cur = *a.Registration.Link
	}
	if enabled && expiresAt != nil && !expiresAt.After(time.Now()) &&
		(!cur.Enabled || cur.ExpiresAt == nil || !cur.ExpiresAt.Equal(*expiresAt)) {
		fields["expiresAt"] = "must be in the future"
	}
	if len(fields) > 0 {
		return LinkView{}, apperr.Validation(fields)
	}
	if expiresAt != nil {
		t := expiresAt.UTC().Truncate(time.Millisecond)
		expiresAt = &t
	}
	set := bson.D{
		{Key: "registration.link.enabled", Value: enabled},
		{Key: "registration.link.expiresAt", Value: expiresAt},
		{Key: "registration.link.cap", Value: cap},
		{Key: "updatedAt", Value: mongox.Now()},
	}
	if cur.Token == "" {
		set = append(set, bson.E{Key: "registration.link.token", Value: newToken()}, bson.E{Key: "registration.link.count", Value: 0})
	}
	out, err := s.updateReg(ctx, auctionID, set)
	if err != nil {
		return LinkView{}, err
	}
	s.record(ctx, auctionID, actorID, activity.TypeRegistrationUpdated, bson.M{"what": "link"})
	return *linkView(out), nil
}

// RotateLink replaces the token; the old link stops working at once.
func (s *Service) RotateLink(ctx context.Context, actorID, auctionID bson.ObjectID) (LinkView, error) {
	a, err := s.repo.get(ctx, auctionID)
	if err != nil {
		return LinkView{}, err
	}
	if a.Kind != KindLocal {
		return LinkView{}, notLocal()
	}
	if a.Registration == nil || a.Registration.Link == nil || a.Registration.Link.Token == "" {
		return LinkView{}, apperr.NotFound("registration link")
	}
	out, err := s.updateReg(ctx, auctionID, bson.D{
		{Key: "registration.link.token", Value: newToken()},
		{Key: "updatedAt", Value: mongox.Now()},
	})
	if err != nil {
		return LinkView{}, err
	}
	s.record(ctx, auctionID, actorID, activity.TypeRegistrationUpdated, bson.M{"what": "link"})
	return *linkView(out), nil
}

func (s *Service) updateReg(ctx context.Context, auctionID bson.ObjectID, set bson.D) (Auction, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	var out Auction
	err := s.repo.c.FindOneAndUpdate(ctx, bson.D{{Key: "_id", Value: auctionID}},
		bson.D{{Key: "$set", Value: set}},
		options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&out)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return Auction{}, apperr.NotFound("auction")
	}
	if err != nil {
		return Auction{}, apperr.Internal(err)
	}
	return out, nil
}

// ByRegToken loads the auction owning a registration token.
func (s *Service) ByRegToken(ctx context.Context, token string) (Auction, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	var a Auction
	err := s.repo.c.FindOne(ctx, bson.D{{Key: "registration.link.token", Value: token}}).Decode(&a)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return Auction{}, apperr.NotFound("registration link")
	}
	if err != nil {
		return Auction{}, apperr.Internal(err)
	}
	return a, nil
}

// ClaimRegSlot takes one place on the link: it succeeds only while the link
// is open. Call it inside the transaction that inserts the player, so a
// failed insert gives the place back.
func (s *Service) ClaimRegSlot(ctx context.Context, auctionID bson.ObjectID, token string, now time.Time) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	res, err := s.repo.c.UpdateOne(ctx, bson.D{
		{Key: "_id", Value: auctionID},
		{Key: "kind", Value: KindLocal},
		{Key: "status", Value: bson.D{{Key: "$in", Value: bson.A{StatusDraft, StatusReady}}}},
		{Key: "registration.link.token", Value: token},
		{Key: "registration.link.enabled", Value: true},
		{Key: "registration.link.expiresAt", Value: bson.D{{Key: "$gt", Value: now}}},
		{Key: "$expr", Value: bson.D{{Key: "$lt", Value: bson.A{"$registration.link.count", "$registration.link.cap"}}}},
	}, bson.D{{Key: "$inc", Value: bson.D{{Key: "registration.link.count", Value: 1}}}})
	if err != nil {
		return false, err
	}
	return res.MatchedCount == 1, nil
}
