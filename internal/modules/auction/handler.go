package auction

import (
	"encoding/json"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	httpx "github.com/rishishah1102/Cricket-Auction-Backend/internal/http"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/http/respond"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auth"
	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/money"
)

type handler struct {
	svc     *Service
	members *MembersService
}

// Money arrives as json.Number so a bad amount is reported on its own field
// ("rules.basePrice") instead of failing the whole body.
type incrementBody struct {
	UpTo json.Number `json:"upTo"`
	Step json.Number `json:"step"`
}

type rulesBody struct {
	Purse              *json.Number     `json:"purse"`
	BasePrice          *json.Number     `json:"basePrice"`
	SquadMin           *int             `json:"squadMin"`
	SquadMax           *int             `json:"squadMax"`
	OverseasMax        *int             `json:"overseasMax"`
	BidMode            *string          `json:"bidMode"`
	Increments         *[]incrementBody `json:"increments"`
	ReserveForMinSquad *bool            `json:"reserveForMinSquad"`
	Unit               *string          `json:"unit"`
	MinBat             *int             `json:"minBat"`
	MinBowl            *int             `json:"minBowl"`
	MinAR              *int             `json:"minAr"`
	MinWK              *int             `json:"minWk"`
}

// apply overlays the provided fields on base.
func (b *rulesBody) apply(base Rules) (Rules, error) {
	fields := map[string]string{}
	r := base
	if b.Purse != nil {
		r.Purse = money.ParseField(*b.Purse, "rules.purse", fields)
	}
	if b.BasePrice != nil {
		r.BasePrice = money.ParseField(*b.BasePrice, "rules.basePrice", fields)
	}
	if b.SquadMin != nil {
		r.SquadMin = *b.SquadMin
	}
	if b.SquadMax != nil {
		r.SquadMax = *b.SquadMax
	}
	if b.OverseasMax != nil {
		r.OverseasMax = *b.OverseasMax
	}
	if b.BidMode != nil {
		r.BidMode = *b.BidMode
	}
	if b.ReserveForMinSquad != nil {
		r.ReserveForMinSquad = *b.ReserveForMinSquad
	}
	if b.Unit != nil {
		r.Unit = *b.Unit
	}
	for _, m := range []struct {
		in  *int
		out *int
	}{{b.MinBat, &r.MinBat}, {b.MinBowl, &r.MinBowl}, {b.MinAR, &r.MinAR}, {b.MinWK, &r.MinWK}} {
		if m.in != nil {
			*m.out = *m.in
		}
	}
	if b.Increments != nil {
		r.Increments = make([]Increment, 0, len(*b.Increments))
		for i, in := range *b.Increments {
			k := "rules.increments[" + strconv.Itoa(i) + "]"
			r.Increments = append(r.Increments, Increment{
				UpTo: money.ParseField(in.UpTo, k+".upTo", fields),
				Step: money.ParseField(in.Step, k+".step", fields),
			})
		}
	}
	if len(fields) > 0 {
		return Rules{}, apperr.Validation(fields)
	}
	return r, nil
}

type createBody struct {
	Name        string     `json:"name" binding:"required,max=200"`
	ImageURL    string     `json:"imageUrl" binding:"max=500"`
	Kind        string     `json:"kind" binding:"required,max=20"`
	ScheduledAt *time.Time `json:"scheduledAt"`
	Rules       *rulesBody `json:"rules"`
}

func (h *handler) create(c *gin.Context) error {
	var b createBody
	if err := httpx.BindJSON(c, &b); err != nil {
		return err
	}
	in := CreateInput{Name: b.Name, ImageURL: b.ImageURL, Kind: b.Kind, ScheduledAt: b.ScheduledAt}
	if b.Rules != nil {
		r, err := b.Rules.apply(DefaultRules())
		if err != nil {
			return err
		}
		in.Rules = &r
	}
	a, err := h.svc.Create(c.Request.Context(), auth.UserID(c), in)
	if err != nil {
		return err
	}
	respond.Created(c, a)
	return nil
}

type joinBody struct {
	Code string `json:"code" binding:"required,max=40"`
}

type joinResult struct {
	MyAuction
	MemberID bson.ObjectID `json:"memberId"`
}

func (h *handler) join(c *gin.Context) error {
	var b joinBody
	if err := httpx.BindJSON(c, &b); err != nil {
		return err
	}
	a, m, err := h.svc.Join(c.Request.Context(), auth.UserID(c), b.Code)
	if err != nil {
		return err
	}
	respond.OK(c, joinResult{
		MyAuction: MyAuction{
			ID: a.ID, Name: a.Name, ImageURL: a.ImageURL, Code: a.Code, Kind: a.Kind, Status: a.Status,
			ScheduledAt: a.ScheduledAt, Counts: a.Counts, Role: m.Role, TeamID: m.TeamID,
		},
		MemberID: m.ID,
	})
	return nil
}

func (h *handler) listMine(c *gin.Context) error {
	list, err := h.svc.ListMine(c.Request.Context(), auth.UserID(c))
	if err != nil {
		return err
	}
	respond.List(c, list, "")
	return nil
}

func (h *handler) get(c *gin.Context) error {
	a, err := h.svc.Get(c.Request.Context(), AuctionID(c))
	if err != nil {
		return err
	}
	respond.OK(c, a)
	return nil
}

type updateBody struct {
	Version     int64      `json:"version" binding:"required,min=1"`
	Name        *string    `json:"name" binding:"omitempty,max=200"`
	ImageURL    *string    `json:"imageUrl" binding:"omitempty,max=500"`
	ScheduledAt *time.Time `json:"scheduledAt"`
	Rules       *rulesBody `json:"rules"`
}

func (h *handler) update(c *gin.Context) error {
	var b updateBody
	if err := httpx.BindJSON(c, &b); err != nil {
		return err
	}
	ctx := c.Request.Context()
	id := AuctionID(c)
	in := UpdateInput{Version: b.Version, Name: b.Name, ImageURL: b.ImageURL, ScheduledAt: b.ScheduledAt}
	if b.Rules != nil {
		cur, err := h.svc.Get(ctx, id)
		if err != nil {
			return err
		}
		r, err := b.Rules.apply(cur.Rules)
		if err != nil {
			return err
		}
		in.Rules = &r
	}
	a, err := h.svc.Update(ctx, auth.UserID(c), id, in)
	if err != nil {
		return err
	}
	respond.OK(c, a)
	return nil
}

func (h *handler) delete(c *gin.Context) error {
	if err := h.svc.Delete(c.Request.Context(), auth.UserID(c), AuctionID(c)); err != nil {
		return err
	}
	respond.NoContent(c)
	return nil
}

func (h *handler) listMembers(c *gin.Context) error {
	list, err := h.members.List(c.Request.Context(), AuctionID(c))
	if err != nil {
		return err
	}
	respond.List(c, list, "")
	return nil
}

type inviteBody struct {
	Email  string  `json:"email" binding:"required,max=254"`
	Role   Role    `json:"role" binding:"required,max=20"`
	TeamID *string `json:"teamId" binding:"omitempty,max=40"`
}

func (h *handler) invite(c *gin.Context) error {
	var b inviteBody
	if err := httpx.BindJSON(c, &b); err != nil {
		return err
	}
	m, err := h.members.Invite(c.Request.Context(), auth.UserID(c), AuctionID(c),
		InviteInput{Email: b.Email, Role: b.Role, TeamID: b.TeamID})
	if err != nil {
		return err
	}
	respond.Created(c, m)
	return nil
}

type updateMemberBody struct {
	Role   *Role   `json:"role" binding:"omitempty,max=20"`
	TeamID *string `json:"teamId" binding:"omitempty,max=40"`
}

func memberID(c *gin.Context) (bson.ObjectID, error) {
	id, err := bson.ObjectIDFromHex(c.Param("memberId"))
	if err != nil {
		return bson.ObjectID{}, apperr.NotFound("member")
	}
	return id, nil
}

func (h *handler) updateMember(c *gin.Context) error {
	mid, err := memberID(c)
	if err != nil {
		return err
	}
	var b updateMemberBody
	if err := httpx.BindJSON(c, &b); err != nil {
		return err
	}
	m, err := h.members.Update(c.Request.Context(), auth.UserID(c), AuctionID(c), mid,
		UpdateMemberInput{Role: b.Role, TeamID: b.TeamID})
	if err != nil {
		return err
	}
	respond.OK(c, m)
	return nil
}

func (h *handler) removeMember(c *gin.Context) error {
	mid, err := memberID(c)
	if err != nil {
		return err
	}
	if err := h.members.Remove(c.Request.Context(), auth.UserID(c), AuctionID(c), mid); err != nil {
		return err
	}
	respond.NoContent(c)
	return nil
}
