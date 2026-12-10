package auction

import (
	"time"

	"github.com/gin-gonic/gin"

	httpx "github.com/rishishah1102/Cricket-Auction-Backend/internal/http"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/http/respond"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auth"
)

type formBody struct {
	Questions []Question `json:"questions" binding:"max=30,dive"`
	Version   int64      `json:"version"`
}

type linkBody struct {
	Enabled   bool       `json:"enabled"`
	ExpiresAt *time.Time `json:"expiresAt"`
	Cap       int        `json:"cap"`
}

func (h *handler) getRegistration(c *gin.Context) error {
	v, err := h.svc.GetRegistration(c.Request.Context(), AuctionID(c), CurrentMember(c).Role == RoleAdmin)
	if err != nil {
		return err
	}
	respond.OK(c, v)
	return nil
}

func (h *handler) saveForm(c *gin.Context) error {
	var b formBody
	if err := httpx.BindJSON(c, &b); err != nil {
		return err
	}
	f, err := h.svc.SaveForm(c.Request.Context(), auth.UserID(c), AuctionID(c), Form{Questions: b.Questions}, b.Version)
	if err != nil {
		return err
	}
	respond.OK(c, f)
	return nil
}

func (h *handler) setLink(c *gin.Context) error {
	var b linkBody
	if err := httpx.BindJSON(c, &b); err != nil {
		return err
	}
	v, err := h.svc.SetLink(c.Request.Context(), auth.UserID(c), AuctionID(c), b.Enabled, b.ExpiresAt, b.Cap)
	if err != nil {
		return err
	}
	respond.OK(c, v)
	return nil
}

func (h *handler) rotateLink(c *gin.Context) error {
	v, err := h.svc.RotateLink(c.Request.Context(), auth.UserID(c), AuctionID(c))
	if err != nil {
		return err
	}
	respond.OK(c, v)
	return nil
}
