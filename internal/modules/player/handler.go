package player

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	httpx "github.com/rishishah1102/Cricket-Auction-Backend/internal/http"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/http/respond"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auction"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auth"
	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/money"
)

type handler struct{ svc *Service }

type statsBody struct {
	Matches    int     `json:"matches" binding:"min=0,max=100000"`
	Runs       int     `json:"runs" binding:"min=0,max=1000000"`
	Wickets    int     `json:"wickets" binding:"min=0,max=100000"`
	StrikeRate float64 `json:"strikeRate" binding:"min=0,max=1000"`
}

func (s statsBody) stats() Stats {
	return Stats{Matches: s.Matches, Runs: s.Runs, Wickets: s.Wickets, StrikeRate: s.StrikeRate}
}

type createBody struct {
	Name         string         `json:"name" binding:"required,max=200"`
	Role         string         `json:"role" binding:"max=30"`
	Country      string         `json:"country" binding:"max=60"`
	Overseas     bool           `json:"overseas"`
	BasePrice    *json.Number   `json:"basePrice"`
	Set          string         `json:"set" binding:"max=40"`
	RealTeam     string         `json:"realTeam" binding:"max=60"`
	BattingStyle string         `json:"battingStyle" binding:"max=60"`
	BowlingStyle string         `json:"bowlingStyle" binding:"max=60"`
	CricbuzzName string         `json:"cricbuzzName" binding:"max=100"`
	PhotoURL     string         `json:"photoUrl" binding:"max=500"`
	Stats        statsBody      `json:"stats"`
	Email        string         `json:"email" binding:"max=254"`
	Answers      map[string]any `json:"answers" binding:"max=30"`
}

func (h *handler) create(c *gin.Context) error {
	var b createBody
	if err := httpx.BindJSON(c, &b); err != nil {
		return err
	}
	in := Input{
		Name: b.Name, Role: b.Role, Country: b.Country, Overseas: b.Overseas, Set: b.Set,
		RealTeam: b.RealTeam, BattingStyle: b.BattingStyle, BowlingStyle: b.BowlingStyle,
		CricbuzzName: b.CricbuzzName, PhotoURL: b.PhotoURL, Stats: b.Stats.stats(),
		Email: b.Email, Answers: b.Answers,
	}
	if b.BasePrice != nil {
		fields := map[string]string{}
		v := money.ParseField(*b.BasePrice, "basePrice", fields)
		if len(fields) > 0 {
			return apperr.Validation(fields)
		}
		in.BasePrice = &v
	}
	p, err := h.svc.Create(c.Request.Context(), auth.UserID(c), auction.AuctionID(c), in)
	if err != nil {
		return err
	}
	respond.Created(c, ForAdmin(p))
	return nil
}

// view adds the admin-only fields when the caller is an admin.
func view(c *gin.Context, p Player) any {
	if auction.CurrentMember(c).Role == auction.RoleAdmin {
		return ForAdmin(p)
	}
	return p
}

func playerID(c *gin.Context) (bson.ObjectID, error) {
	id, err := bson.ObjectIDFromHex(c.Param("playerId"))
	if err != nil {
		return bson.ObjectID{}, apperr.NotFound("player")
	}
	return id, nil
}

func (h *handler) get(c *gin.Context) error {
	id, err := playerID(c)
	if err != nil {
		return err
	}
	p, err := h.svc.Get(c.Request.Context(), auction.AuctionID(c), id)
	if err != nil {
		return err
	}
	respond.OK(c, view(c, p))
	return nil
}

func (h *handler) list(c *gin.Context) error {
	fields := map[string]string{}
	f := Filter{Status: c.Query("status"), Role: c.Query("role"), Set: c.Query("set"), Q: c.Query("q")}
	if len(f.Q) > 100 {
		fields["q"] = "must be at most 100 characters"
	}
	if raw := c.Query("teamId"); raw != "" {
		id, err := bson.ObjectIDFromHex(raw)
		if err != nil {
			fields["teamId"] = "is not a valid id"
		} else {
			f.TeamID = &id
		}
	}
	atoi := func(key string, dst *int) {
		if raw := c.Query(key); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil {
				fields[key] = "must be a whole number"
				return
			}
			*dst = n
		}
	}
	atoi("after", &f.After)
	atoi("limit", &f.Limit)
	if len(fields) > 0 {
		return apperr.Validation(fields)
	}
	list, next, err := h.svc.List(c.Request.Context(), auction.AuctionID(c), f)
	if err != nil {
		return err
	}
	if auction.CurrentMember(c).Role == auction.RoleAdmin {
		out := make([]AdminView, len(list))
		for i, p := range list {
			out[i] = ForAdmin(p)
		}
		respond.List(c, out, next)
		return nil
	}
	respond.List(c, list, next)
	return nil
}

type patchBody struct {
	Version      int64          `json:"version" binding:"required,min=1"`
	Name         *string        `json:"name" binding:"omitempty,max=200"`
	Role         *string        `json:"role" binding:"omitempty,max=30"`
	Country      *string        `json:"country" binding:"omitempty,max=60"`
	Overseas     *bool          `json:"overseas"`
	BasePrice    *json.Number   `json:"basePrice"`
	Set          *string        `json:"set" binding:"omitempty,max=40"`
	RealTeam     *string        `json:"realTeam" binding:"omitempty,max=60"`
	BattingStyle *string        `json:"battingStyle" binding:"omitempty,max=60"`
	BowlingStyle *string        `json:"bowlingStyle" binding:"omitempty,max=60"`
	CricbuzzName *string        `json:"cricbuzzName" binding:"omitempty,max=100"`
	CricbuzzID   *int           `json:"cricbuzzId" binding:"omitempty,min=0,max=1000000000"`
	PhotoURL     *string        `json:"photoUrl" binding:"omitempty,max=500"`
	Stats        *statsBody     `json:"stats"`
	Email        *string        `json:"email" binding:"omitempty,max=254"`
	Answers      map[string]any `json:"answers" binding:"omitempty,max=30"`
}

func (h *handler) update(c *gin.Context) error {
	id, err := playerID(c)
	if err != nil {
		return err
	}
	var b patchBody
	if err := httpx.BindJSON(c, &b); err != nil {
		return err
	}
	patch := Patch{
		Version: b.Version, Name: b.Name, Role: b.Role, Country: b.Country, Overseas: b.Overseas,
		Set: b.Set, RealTeam: b.RealTeam, BattingStyle: b.BattingStyle, BowlingStyle: b.BowlingStyle,
		CricbuzzName: b.CricbuzzName, CricbuzzID: b.CricbuzzID, PhotoURL: b.PhotoURL,
		Email: b.Email, Answers: b.Answers,
	}
	if b.BasePrice != nil {
		fields := map[string]string{}
		v := money.ParseField(*b.BasePrice, "basePrice", fields)
		if len(fields) > 0 {
			return apperr.Validation(fields)
		}
		patch.BasePrice = &v
	}
	if b.Stats != nil {
		s := b.Stats.stats()
		patch.Stats = &s
	}
	p, err := h.svc.Update(c.Request.Context(), auth.UserID(c), auction.AuctionID(c), id, patch)
	if err != nil {
		return err
	}
	respond.OK(c, ForAdmin(p))
	return nil
}

func (h *handler) delete(c *gin.Context) error {
	id, err := playerID(c)
	if err != nil {
		return err
	}
	if err := h.svc.Delete(c.Request.Context(), auth.UserID(c), auction.AuctionID(c), id); err != nil {
		return err
	}
	respond.NoContent(c)
	return nil
}

func (h *handler) release(c *gin.Context) error {
	id, err := playerID(c)
	if err != nil {
		return err
	}
	p, err := h.svc.Release(c.Request.Context(), auth.UserID(c), auction.AuctionID(c), id)
	if err != nil {
		return err
	}
	respond.OK(c, p)
	return nil
}

// importMaxBytes is the upload cap for the import route (the global cap is 1 MiB).
const importMaxBytes = 2 << 20

func fileError(msg string) error {
	return apperr.Validation(map[string]string{"file": msg})
}

func (h *handler) importPlayers(c *gin.Context) error {
	dryRun := false
	switch c.Query("dryRun") {
	case "", "false":
	case "true":
		dryRun = true
	default:
		return apperr.Validation(map[string]string{"dryRun": "must be true or false"})
	}
	fh, err := c.FormFile("file")
	if c.Request.MultipartForm != nil {
		defer func() { _ = c.Request.MultipartForm.RemoveAll() }()
	}
	if err != nil {
		var mbe *http.MaxBytesError
		switch {
		case errors.As(err, &mbe):
			return apperr.New(http.StatusRequestEntityTooLarge, apperr.ValidationFailed, "Some fields need fixing.").
				WithFields(map[string]string{"file": "is too large (max 2 MB)"})
		case errors.Is(err, http.ErrMissingFile), errors.Is(err, http.ErrNotMultipart):
			return fileError("is required")
		}
		return fileError("could not be read")
	}
	if !strings.EqualFold(filepath.Ext(fh.Filename), ".xlsx") {
		return fileError("must be an .xlsx file")
	}
	f, err := fh.Open()
	if err != nil {
		return fileError("could not be read")
	}
	defer f.Close()
	magic := make([]byte, 4)
	if _, err := io.ReadFull(f, magic); err != nil || !bytes.Equal(magic, []byte("PK\x03\x04")) {
		return fileError("must be an .xlsx file")
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return fileError("could not be read")
	}
	res, err := h.svc.Import(c.Request.Context(), auth.UserID(c), auction.AuctionID(c), f, dryRun)
	if err != nil {
		return err
	}
	respond.OK(c, res)
	return nil
}

func (h *handler) template(c *gin.Context) error {
	a, err := h.svc.auctions.Get(c.Request.Context(), auction.AuctionID(c))
	if err != nil {
		return err
	}
	get, name := Template, "cric-auction-players.xlsx"
	if a.Kind == auction.KindLocal {
		get, name = LocalTemplate, "cric-auction-players-local.xlsx"
	}
	b, err := get()
	if err != nil {
		return apperr.Internal(err)
	}
	c.Header("Cache-Control", "private, max-age=86400")
	c.Header("Content-Disposition", `attachment; filename="`+name+`"`)
	c.Data(http.StatusOK, "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", b)
	return nil
}

func (h *handler) importCricbuzz(c *gin.Context) error {
	var body struct {
		Players []CricbuzzRow `json:"players"`
	}
	if err := httpx.BindJSON(c, &body); err != nil {
		return err
	}
	res, err := h.svc.ImportCricbuzz(c.Request.Context(), auth.UserID(c), auction.AuctionID(c), body.Players)
	if err != nil {
		return err
	}
	respond.OK(c, res)
	return nil
}
