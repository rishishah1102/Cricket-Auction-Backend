package auction

import (
	"crypto/rand"
	"fmt"
	"math/big"
	"strings"
)

// GenerateCode builds a join code like "WPL-4821" from the auction name:
// the initials of up to 3 alphanumeric words (a single word gives its first 3
// letters), or "AUC" when nothing usable remains, then 4 random digits.
func GenerateCode(name string) string {
	words := strings.FieldsFunc(name, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9')
	})
	var prefix string
	switch {
	case len(words) == 0:
		prefix = "AUC"
	case len(words) == 1:
		prefix = words[0]
		if len(prefix) > 3 {
			prefix = prefix[:3]
		}
	default:
		var b strings.Builder
		for i := 0; i < len(words) && i < 3; i++ {
			b.WriteByte(words[i][0])
		}
		prefix = b.String()
	}
	n, err := rand.Int(rand.Reader, big.NewInt(10000))
	if err != nil {
		panic("auction: crypto/rand failed: " + err.Error())
	}
	return fmt.Sprintf("%s-%04d", strings.ToUpper(prefix), n.Int64())
}
