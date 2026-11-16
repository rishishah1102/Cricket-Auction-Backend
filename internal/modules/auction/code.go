package auction

import (
	"crypto/rand"
	"strings"
)

// codeAlphabet is Crockford base32: no I, L, O or U, so codes read aloud and
// typed by hand are unambiguous.
const codeAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// codeSuffixLen random characters give 32^6 ≈ 1.07e9 codes per prefix (30 bits),
// which keeps a join code guess-resistant while short enough to share verbally.
const codeSuffixLen = 6

// GenerateCode builds a join code like "WPL-7K3Q9M" from the auction name:
// the initials of up to 3 alphanumeric words (a single word gives its first 3
// letters), or "AUC" when nothing usable remains, then 6 random Crockford
// base32 characters from crypto/rand. The prefix is only a readable label.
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
	var buf [codeSuffixLen]byte
	if _, err := rand.Read(buf[:]); err != nil {
		panic("auction: crypto/rand failed: " + err.Error())
	}
	var b strings.Builder
	b.Grow(len(prefix) + 1 + codeSuffixLen)
	b.WriteString(strings.ToUpper(prefix))
	b.WriteByte('-')
	for _, v := range buf {
		b.WriteByte(codeAlphabet[v&31]) // 256 is a multiple of 32: no modulo bias
	}
	return b.String()
}
