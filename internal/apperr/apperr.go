// Package apperr is the single error model for the API. Handlers return
// *Error values; respond.Error turns them into the response envelope.
package apperr

import (
	"errors"
	"net/http"
	"strings"
)

// Stable codes the UI switches on.
const (
	UnauthenticatedCode  = "UNAUTHENTICATED"
	TokenExpired         = "TOKEN_EXPIRED"
	ForbiddenCode        = "FORBIDDEN"
	NotFoundCode         = "NOT_FOUND"
	ConflictCode         = "CONFLICT"
	RateLimited          = "RATE_LIMITED"
	OTPInvalid           = "OTP_INVALID"
	OTPExpired           = "OTP_EXPIRED"
	OTPTooManyAttempts   = "OTP_TOO_MANY_ATTEMPTS"
	PurseExceeded        = "PURSE_EXCEEDED"
	PurseBelowSpent      = "PURSE_BELOW_SPENT"
	SquadFull            = "SQUAD_FULL"
	OverseasLimit        = "OVERSEAS_LIMIT"
	RoleMinimums         = "ROLE_MINIMUMS"
	BidTooLow            = "BID_TOO_LOW"
	LotClosed            = "LOT_CLOSED"
	RulesLocked          = "RULES_LOCKED"
	TeamHasPlayers       = "TEAM_HAS_PLAYERS"
	ImportInvalid        = "IMPORT_INVALID"
	UpstreamUnavailable  = "UPSTREAM_UNAVAILABLE"
	InternalCode         = "INTERNAL"
	ValidationFailed     = "VALIDATION_FAILED"
	LastAdmin            = "LAST_ADMIN"
	AlreadyExists        = "ALREADY_EXISTS"
	MethodNotAllowedCode = "METHOD_NOT_ALLOWED"
	AlreadyTop           = "ALREADY_TOP"
	NotLive              = "NOT_LIVE"
	AuctionPaused        = "AUCTION_PAUSED"
	NoBids               = "NO_BIDS"
	LotOpen              = "LOT_OPEN"
	NoPlayers            = "NO_PLAYERS"
	NotReady             = "NOT_READY"
	MediaUnavailable     = "MEDIA_UNAVAILABLE"
	Busy                 = "BUSY"
)

// Season (fantasy points) codes.
const (
	NotFantasy       = "NOT_FANTASY"
	RoundLocked      = "ROUND_LOCKED"
	RoundNotOpen     = "ROUND_NOT_OPEN"
	LineupInvalid    = "LINEUP_INVALID"
	MatchNotComplete = "MATCH_NOT_COMPLETE"
	SyncInProgress   = "SYNC_IN_PROGRESS"
	MappingConflict  = "MAPPING_CONFLICT"
	QuotaExhausted   = "QUOTA_EXHAUSTED"
	NotConfigured    = "NOT_CONFIGURED"
	PreviewStale     = "PREVIEW_STALE"
)

// Error is an API error. Cause is logged, never sent to the client.
type Error struct {
	Code    string
	Status  int
	Message string
	Fields  map[string]string
	Cause   error
}

func (e *Error) Error() string {
	if e.Cause != nil {
		return e.Code + ": " + e.Message + ": " + e.Cause.Error()
	}
	return e.Code + ": " + e.Message
}

func (e *Error) Unwrap() error { return e.Cause }

// WithCause returns a copy carrying cause.
func (e *Error) WithCause(cause error) *Error {
	c := *e
	c.Cause = cause
	return &c
}

// WithFields returns a copy carrying per-field messages.
func (e *Error) WithFields(fields map[string]string) *Error {
	c := *e
	c.Fields = fields
	return &c
}

func New(status int, code, msg string) *Error {
	return &Error{Code: code, Status: status, Message: msg}
}

func Validation(fields map[string]string) *Error {
	return New(http.StatusUnprocessableEntity, ValidationFailed, "Some fields need fixing.").WithFields(fields)
}

func NotFound(what string) *Error {
	if what == "" {
		what = "resource"
	}
	msg := strings.ToUpper(what[:1]) + what[1:] + " not found."
	return New(http.StatusNotFound, NotFoundCode, msg)
}

func Forbidden() *Error {
	return New(http.StatusForbidden, ForbiddenCode, "You don't have access to do that.")
}

// Unauthenticated takes UNAUTHENTICATED or TOKEN_EXPIRED; empty means UNAUTHENTICATED.
func Unauthenticated(code string) *Error {
	if code == "" {
		code = UnauthenticatedCode
	}
	return New(http.StatusUnauthorized, code, "Please sign in again.")
}

func Conflict(msg string) *Error {
	if msg == "" {
		msg = "This was changed by someone else. Refresh and try again."
	}
	return New(http.StatusConflict, ConflictCode, msg)
}

func Internal(cause error) *Error {
	return New(http.StatusInternalServerError, InternalCode, "Something went wrong. Please try again.").WithCause(cause)
}

func Upstream(service string, cause error) *Error {
	if service == "" {
		service = "A service"
	}
	return New(http.StatusBadGateway, UpstreamUnavailable, service+" is not responding. Please try again.").WithCause(cause)
}

// As returns the *Error inside err, or wraps err as Internal.
func As(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return Internal(err)
}
