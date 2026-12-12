// Package money holds the auction currency type. Amounts are stored as an
// integer count of hundredths of the auction's unit (crore by default; a local
// auction may count in lakh or thousand), so no float is ever used.
package money

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Cr is an amount in hundredths of a crore: 125 is 1.25 Cr.
type Cr int64

// ErrFormat is returned for text that is not a non-negative crore amount with at most 2 decimals.
var ErrFormat = errors.New("must be an amount with at most 2 decimals")

var crPattern = regexp.MustCompile(`^([0-9]{1,12})(?:\.([0-9]{1,2}))?$`)

// ParseCr parses decimal crore text such as "1.5", "1.50" or "2".
func ParseCr(s string) (Cr, error) {
	m := crPattern.FindStringSubmatch(s)
	if m == nil {
		return 0, ErrFormat
	}
	whole, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return 0, ErrFormat
	}
	frac := m[2]
	for len(frac) < 2 {
		frac += "0"
	}
	hundredths, _ := strconv.ParseInt(frac, 10, 64)
	return Cr(whole*100 + hundredths), nil
}

func (c Cr) plain() string {
	v := int64(c)
	sign := ""
	if v < 0 {
		sign = "-"
		v = -v
	}
	return fmt.Sprintf("%s%d.%02d", sign, v/100, v%100)
}

// MarshalJSON writes the amount as a JSON number with exactly 2 decimals.
func (c Cr) MarshalJSON() ([]byte, error) { return []byte(c.plain()), nil }

// UnmarshalJSON reads a JSON number exactly (no float round trip).
func (c *Cr) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if string(b) == "null" {
		return nil
	}
	v, err := ParseCr(string(b))
	if err != nil {
		return err
	}
	*c = v
	return nil
}

// ParseField reads a crore amount from a JSON number for a request field. A
// bad amount is recorded in fields under key and zero is returned.
func ParseField(n json.Number, key string, fields map[string]string) Cr {
	s := n.String()
	switch {
	case s == "":
		fields[key] = "is required"
		return 0
	case strings.HasPrefix(s, "-"):
		fields[key] = "must be zero or more"
		return 0
	}
	v, err := ParseCr(s)
	if err != nil {
		fields[key] = ErrFormat.Error()
	}
	return v
}

// Units an auction can count money in.
const (
	UnitCrore    = "cr"
	UnitLakh     = "l"
	UnitThousand = "k"
)

// ValidUnit reports whether u is a known unit ("" means crore).
func ValidUnit(u string) bool {
	return u == "" || u == UnitCrore || u == UnitLakh || u == UnitThousand
}

// UnitSuffix is the short label shown after an amount: Cr, L or K.
func UnitSuffix(u string) string {
	switch u {
	case UnitLakh:
		return "L"
	case UnitThousand:
		return "K"
	default:
		return "Cr"
	}
}

// Format renders the amount in crore, e.g. "₹1.25 Cr".
func Format(c Cr) string { return FormatIn(c, UnitCrore) }

// FormatIn renders the amount in unit u, e.g. "₹1.25 L".
func FormatIn(c Cr, u string) string { return "₹" + c.plain() + " " + UnitSuffix(u) }
