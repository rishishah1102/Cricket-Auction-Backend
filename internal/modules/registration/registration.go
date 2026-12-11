// Package registration serves the public sign-up link of a local auction:
// anyone holding a live link can register as a player, no account needed.
package registration

import (
	"context"
	"net/http"
	"regexp"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	httpx "github.com/rishishah1102/Cricket-Auction-Backend/internal/http"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/http/respond"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auction"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/player"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"

	"go.mongodb.org/mongo-driver/v2/mongo"
)

// ClosedCode is returned (410) when a link does not take registrations.
const ClosedCode = "REGISTRATION_CLOSED"

const maxTries = 3

var tokenRe = regexp.MustCompile(`^[A-Za-z0-9_-]{20,64}$`)

// Routes mounts the public endpoints.
type Routes struct {
	client   *mongo.Client
	auctions *auction.Service
	players  *player.Service
}

// NewRoutes builds the routes.
func NewRoutes(client *mongo.Client, auctions *auction.Service, players *player.Service) *Routes {
	return &Routes{client: client, auctions: auctions, players: players}
}

// Register mounts GET/POST /register/:token without authentication.
func (r *Routes) Register(api *gin.RouterGroup) {
	api.GET("/register/:token", httpx.H(r.get))
	api.POST("/register/:token", httpx.H(r.post))
}

type publicView struct {
	AuctionName string             `json:"auctionName"`
	ImageURL    string             `json:"imageUrl"`
	Questions   []auction.Question `json:"questions"`
	Status      string             `json:"status"`
	ExpiresAt   *time.Time         `json:"expiresAt"`
}

var closedMsg = map[string]string{
	auction.LinkExpired: "Registration has closed.",
	auction.LinkOff:     "This link is no longer active.",
	auction.LinkFull:    "Registration is full.",
	auction.LinkStarted: "The auction has already started.",
	"invalid":           "This link is no longer active.",
}

func closed(reason string) error {
	return apperr.New(http.StatusGone, ClosedCode, closedMsg[reason]).WithFields(map[string]string{"reason": reason})
}

// load finds the auction for the token; a malformed or unknown token is
// reported the same way.
func (r *Routes) load(ctx context.Context, token string) (auction.Auction, bool, error) {
	if !tokenRe.MatchString(token) {
		return auction.Auction{}, false, nil
	}
	a, err := r.auctions.ByRegToken(ctx, token)
	if err != nil {
		if apperr.As(err).Status == http.StatusNotFound {
			return auction.Auction{}, false, nil
		}
		return auction.Auction{}, false, err
	}
	return a, a.Kind == auction.KindLocal, nil
}

func (r *Routes) get(c *gin.Context) error {
	a, ok, err := r.load(c.Request.Context(), c.Param("token"))
	if err != nil {
		return err
	}
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"data": gin.H{"status": "invalid"}})
		return nil
	}
	v := publicView{AuctionName: a.Name, ImageURL: a.ImageURL, Questions: a.RegForm().Questions,
		Status: auction.LinkStatus(a, time.Now())}
	if a.Registration != nil && a.Registration.Link != nil {
		v.ExpiresAt = a.Registration.Link.ExpiresAt
	}
	respond.OK(c, v)
	return nil
}

type submitBody struct {
	Answers map[string]any `json:"answers" binding:"required,max=40"`
}

func (r *Routes) post(c *gin.Context) error {
	ctx := c.Request.Context()
	token := c.Param("token")
	a, ok, err := r.load(ctx, token)
	if err != nil {
		return err
	}
	if !ok {
		return closed("invalid")
	}
	if st := auction.LinkStatus(a, time.Now()); st != auction.LinkOpen {
		return closed(st)
	}
	var b submitBody
	if err := httpx.BindJSON(c, &b); err != nil {
		return err
	}
	p, fields := r.players.BuildRegistered(a, b.Answers)
	if len(fields) > 0 {
		return apperr.Validation(fields)
	}
	for try := 0; try < maxTries; try++ {
		var claimed bool
		err = mongox.WithTx(ctx, r.client, func(ctx context.Context) error {
			var err error
			if claimed, err = r.auctions.ClaimRegSlot(ctx, a.ID, token, time.Now()); err != nil || !claimed {
				return err
			}
			return r.players.InsertRegistered(ctx, &p)
		})
		if err == nil && !claimed {
			cur, gerr := r.auctions.Get(ctx, a.ID)
			if gerr != nil {
				return gerr
			}
			st := auction.LinkStatus(cur, time.Now())
			if st == auction.LinkOpen || st == auction.LinkNone {
				st = "invalid" // the token was rotated meanwhile
			}
			return closed(st)
		}
		if err == nil {
			r.players.RecordRegistered(ctx, p)
			respond.Created(c, gin.H{"name": p.Name})
			return nil
		}
		if !mongox.IsDuplicateKey(err) {
			return apperr.As(err)
		}
		if r.players.EmailTaken(ctx, a.ID, p.Email) {
			return apperr.Validation(map[string]string{"email": player.ErrEmailTaken})
		}
	}
	return apperr.Internal(err)
}
