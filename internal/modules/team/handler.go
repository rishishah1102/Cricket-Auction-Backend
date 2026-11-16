package team

import (
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	httpx "github.com/rishishah1102/Cricket-Auction-Backend/internal/http"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/http/respond"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auction"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auth"
)

type handler struct{ svc *Service }

type createBody struct {
	Name      string `json:"name" binding:"required,max=100"`
	ShortCode string `json:"shortCode" binding:"max=10"`
	Color     string `json:"color" binding:"max=20"`
	LogoURL   string `json:"logoUrl" binding:"max=500"`
}

type updateBody struct {
	Version   int64   `json:"version" binding:"required,min=1"`
	Name      *string `json:"name" binding:"omitempty,max=100"`
	ShortCode *string `json:"shortCode" binding:"omitempty,max=10"`
	Color     *string `json:"color" binding:"omitempty,max=20"`
	LogoURL   *string `json:"logoUrl" binding:"omitempty,max=500"`
}

func (h *handler) create(c *gin.Context) error {
	var b createBody
	if err := httpx.BindJSON(c, &b); err != nil {
		return err
	}
	t, err := h.svc.Create(c.Request.Context(), auth.UserID(c), auction.AuctionID(c),
		CreateInput{Name: b.Name, ShortCode: b.ShortCode, Color: b.Color, LogoURL: b.LogoURL})
	if err != nil {
		return err
	}
	respond.Created(c, t)
	return nil
}

func (h *handler) list(c *gin.Context) error {
	ts, err := h.svc.List(c.Request.Context(), auction.AuctionID(c))
	if err != nil {
		return err
	}
	respond.List(c, ts, "")
	return nil
}

func (h *handler) get(c *gin.Context) error {
	id, err := teamID(c)
	if err != nil {
		return err
	}
	d, err := h.svc.Get(c.Request.Context(), auction.AuctionID(c), id)
	if err != nil {
		return err
	}
	respond.OK(c, d)
	return nil
}

func (h *handler) update(c *gin.Context) error {
	id, err := teamID(c)
	if err != nil {
		return err
	}
	var b updateBody
	if err := httpx.BindJSON(c, &b); err != nil {
		return err
	}
	t, err := h.svc.Update(c.Request.Context(), auth.UserID(c), auction.AuctionID(c), id,
		UpdateInput{Version: b.Version, Name: b.Name, ShortCode: b.ShortCode, Color: b.Color, LogoURL: b.LogoURL})
	if err != nil {
		return err
	}
	respond.OK(c, t)
	return nil
}

func (h *handler) delete(c *gin.Context) error {
	id, err := teamID(c)
	if err != nil {
		return err
	}
	if err := h.svc.Delete(c.Request.Context(), auth.UserID(c), auction.AuctionID(c), id); err != nil {
		return err
	}
	respond.NoContent(c)
	return nil
}

func teamID(c *gin.Context) (bson.ObjectID, error) {
	id, err := bson.ObjectIDFromHex(c.Param("teamId"))
	if err != nil {
		return bson.ObjectID{}, apperr.NotFound("team")
	}
	return id, nil
}
