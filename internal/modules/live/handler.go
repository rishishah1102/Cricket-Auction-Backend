package live

import (
	"github.com/gin-gonic/gin"

	httpx "github.com/rishishah1102/Cricket-Auction-Backend/internal/http"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/http/respond"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auction"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auth"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/realtime"
)

type handler struct {
	hub   *realtime.Hub
	media *MediaService
}

// snapshot returns the same state a WebSocket client gets on join, for
// clients that have not opened a socket yet.
func (h *handler) snapshot(c *gin.Context) error {
	m := auction.CurrentMember(c)
	b, err := h.hub.Snapshot(c.Request.Context(), m.AuctionID, realtime.Peer{
		UserID: auth.UserID(c), Role: string(m.Role), TeamID: m.TeamID,
	})
	if err != nil {
		return err
	}
	respond.OK(c, b)
	return nil
}

type mediaTokenReq struct {
	FailedProject string `json:"failedProject" binding:"omitempty,oneof=primary fallback"`
}

// mediaToken mints a LiveKit token; the body is optional.
func (h *handler) mediaToken(c *gin.Context) error {
	var req mediaTokenReq
	if c.Request.ContentLength != 0 {
		if err := httpx.BindJSON(c, &req); err != nil {
			return err
		}
	}
	out, err := h.media.Token(c.Request.Context(), auction.CurrentMember(c), auth.UserID(c), req.FailedProject)
	if err != nil {
		return err
	}
	respond.OK(c, out)
	return nil
}

func (h *handler) muteAll(c *gin.Context) error {
	n, err := h.media.MuteAll(c.Request.Context(), auction.AuctionID(c), auth.UserID(c))
	if err != nil {
		return err
	}
	respond.OK(c, gin.H{"muted": n})
	return nil
}

type micsReq struct {
	Locked *bool `json:"locked" binding:"required"`
}

func (h *handler) mics(c *gin.Context) error {
	var req micsReq
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	out, err := h.media.SetMics(c.Request.Context(), auction.AuctionID(c), *req.Locked)
	if err != nil {
		return err
	}
	respond.OK(c, out)
	return nil
}

func (h *handler) usage(c *gin.Context) error {
	out, err := h.media.Usage(c.Request.Context(), auction.AuctionID(c))
	if err != nil {
		return err
	}
	respond.OK(c, out)
	return nil
}

type projectReq struct {
	Project string `json:"project" binding:"required,oneof=primary fallback"`
}

func (h *handler) project(c *gin.Context) error {
	var req projectReq
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	out, err := h.media.SetProject(c.Request.Context(), auction.AuctionID(c), req.Project)
	if err != nil {
		return err
	}
	respond.OK(c, out)
	return nil
}
