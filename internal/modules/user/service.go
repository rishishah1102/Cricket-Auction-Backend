package user

import (
	"context"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
)

var mobilePattern = regexp.MustCompile(`^[0-9+ -]{7,16}$`)

// Allowed values for profile fields (spec 5.1). Empty always means "not set".
var profileEnums = map[string][]string{
	"role":         {"batter", "bowler", "allrounder", "keeper"},
	"battingHand":  {"left", "right"},
	"battingOrder": {"top", "middle", "lower"},
	"battingStyle": {"anchor", "aggressive", "finisher"},
	"bowlingArm":   {"left", "right"},
	"bowlingType":  {"pace", "medium", "off-spin", "leg-spin", "left-arm-spin", "none"},
}

// Service holds user business rules.
type Service struct {
	repo           *repo
	cloudinaryHost string
}

func NewService(db *mongo.Database, cloudinaryHost string) *Service {
	return &Service{repo: newRepo(db), cloudinaryHost: cloudinaryHost}
}

// FindOrCreate returns the user for email, creating it on first sign-in.
// The bool is true when the user was just created.
func (s *Service) FindOrCreate(ctx context.Context, email string) (User, bool, error) {
	var created bool
	var err error
	// A concurrent first sign-in can lose the unique-index race once; retry.
	for attempt := 0; attempt < 2; attempt++ {
		created, err = s.repo.upsert(ctx, email)
		if err == nil || !mongox.IsDuplicateKey(err) {
			break
		}
	}
	if err != nil {
		return User{}, false, apperr.Internal(err)
	}
	u, err := s.repo.getByEmail(ctx, email)
	if err != nil {
		return User{}, false, err
	}
	return u, created, nil
}

func (s *Service) Get(ctx context.Context, id bson.ObjectID) (User, error) {
	return s.repo.get(ctx, id)
}

// UpdateProfile applies the non-nil fields of in.
func (s *Service) UpdateProfile(ctx context.Context, id bson.ObjectID, in UpdateInput) (User, error) {
	fields := map[string]string{}
	set := bson.D{}

	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if n := utf8.RuneCountInString(name); n < 1 || n > 80 {
			fields["name"] = "must be 1 to 80 characters"
		} else {
			set = append(set, bson.E{Key: "name", Value: name})
		}
	}
	if in.Mobile != nil {
		mobile := strings.TrimSpace(*in.Mobile)
		if !mobilePattern.MatchString(mobile) {
			fields["mobile"] = "must be 7 to 16 digits, spaces, + or -"
		} else {
			set = append(set, bson.E{Key: "mobile", Value: mobile})
		}
	}
	if in.PhotoURL != nil {
		if *in.PhotoURL != "" && !s.validPhotoURL(*in.PhotoURL) {
			fields["photoUrl"] = "must be an https image hosted on " + s.cloudinaryHost
		} else {
			set = append(set, bson.E{Key: "photoUrl", Value: *in.PhotoURL})
		}
	}
	if p := in.Profile; p != nil {
		for _, f := range []struct {
			key string
			val *string
		}{
			{"role", p.Role}, {"battingHand", p.BattingHand}, {"battingOrder", p.BattingOrder},
			{"battingStyle", p.BattingStyle}, {"bowlingArm", p.BowlingArm}, {"bowlingType", p.BowlingType},
		} {
			if f.val == nil {
				continue
			}
			if !oneOf(*f.val, profileEnums[f.key]) {
				fields["profile."+f.key] = "must be one of: " + strings.Join(profileEnums[f.key], ", ")
				continue
			}
			set = append(set, bson.E{Key: "profile." + f.key, Value: *f.val})
		}
	}
	if len(fields) > 0 {
		return User{}, apperr.Validation(fields)
	}

	if len(set) == 0 {
		return s.repo.get(ctx, id)
	}
	set = append(set, bson.E{Key: "updatedAt", Value: mongox.Now()})
	u, err := s.repo.update(ctx, id, set)
	if err != nil {
		return User{}, err
	}
	// Onboarding completes once a name and a role are both present. The
	// conditional write is atomic, so concurrent updates cannot miss it.
	if !u.Onboarded && u.Name != "" && u.Profile.Role != "" {
		done, err := s.repo.markOnboarded(ctx, id)
		if err != nil {
			return User{}, err
		}
		if done {
			return s.repo.get(ctx, id)
		}
	}
	return u, nil
}

func (s *Service) validPhotoURL(raw string) bool {
	if len(raw) > 500 {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return u.Scheme == "https" && u.Hostname() == s.cloudinaryHost && u.User == nil && u.Port() == ""
}

func oneOf(v string, allowed []string) bool {
	if v == "" {
		return true
	}
	for _, a := range allowed {
		if v == a {
			return true
		}
	}
	return false
}
