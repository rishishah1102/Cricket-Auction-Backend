package auth

import (
	"github.com/gin-gonic/gin"

	httpx "github.com/rishishah1102/Cricket-Auction-Backend/internal/http"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/http/respond"
)

type handler struct{ svc *Service }

type requestOTPBody struct {
	Email string `json:"email" binding:"required,max=254"`
}

type verifyBody struct {
	Email string `json:"email" binding:"required,max=254"`
	Code  string `json:"code" binding:"required,len=6,numeric"`
}

type tokenBody struct {
	RefreshToken string `json:"refreshToken" binding:"required,max=128"`
}

func ua(c *gin.Context) string {
	s := c.Request.UserAgent()
	if len(s) > 256 {
		s = s[:256]
	}
	return s
}

func (h *handler) requestOTP(c *gin.Context) error {
	var b requestOTPBody
	if err := httpx.BindJSON(c, &b); err != nil {
		return err
	}
	if err := h.svc.RequestOTP(c.Request.Context(), b.Email); err != nil {
		return err
	}
	c.JSON(202, gin.H{"data": gin.H{"sent": true}})
	return nil
}

func (h *handler) verify(c *gin.Context) error {
	var b verifyBody
	if err := httpx.BindJSON(c, &b); err != nil {
		return err
	}
	res, err := h.svc.Verify(c.Request.Context(), b.Email, b.Code, ua(c), httpx.ClientIP(c))
	if err != nil {
		return err
	}
	respond.OK(c, res)
	return nil
}

func (h *handler) refresh(c *gin.Context) error {
	var b tokenBody
	if err := httpx.BindJSON(c, &b); err != nil {
		return err
	}
	res, err := h.svc.Refresh(c.Request.Context(), b.RefreshToken, ua(c), httpx.ClientIP(c))
	if err != nil {
		return err
	}
	respond.OK(c, res)
	return nil
}

func (h *handler) logout(c *gin.Context) error {
	var b tokenBody
	if err := httpx.BindJSON(c, &b); err != nil {
		return err
	}
	if err := h.svc.Logout(c.Request.Context(), b.RefreshToken); err != nil {
		return err
	}
	respond.NoContent(c)
	return nil
}
