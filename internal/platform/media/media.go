// Package media validates user-supplied image URLs.
package media

import (
	"net/url"
	"strings"
)

const maxURLLen = 500

// cricbuzzPhotos is the Cricbuzz CDN that imported players' headshots use.
const cricbuzzPhotos = "static.cricbuzz.com"

// Validator accepts only https image URLs hosted on one configured host (and
// the Cricbuzz headshot CDN).
type Validator struct{ host string }

// NewValidator returns a Validator for the given bare host name (e.g. res.cloudinary.com).
func NewValidator(host string) *Validator {
	return &Validator{host: strings.ToLower(host)}
}

// Host returns the allowed host.
func (v *Validator) Host() string { return v.host }

// Valid reports whether raw is an https URL on the allowed host, without
// credentials or an explicit port.
func (v *Validator) Valid(raw string) bool {
	if len(raw) > maxURLLen {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return u.Scheme == "https" && (strings.EqualFold(u.Hostname(), v.host) || strings.EqualFold(u.Hostname(), cricbuzzPhotos)) && u.User == nil && u.Port() == ""
}

// Message is the validation message to report for a rejected URL.
func (v *Validator) Message() string {
	return "must be an https image hosted on " + v.host
}
