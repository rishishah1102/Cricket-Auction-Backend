package scoring

import "strings"

// aliasMap maps lowercased name variants to the canonical scorecard name.
// An empty value marks a name that fits several players (ambiguous).
type aliasMap map[string]string

// buildAliases makes batter and bowler names canonical. A name used in an
// outdec with no exact (case-insensitive) match maps to the canonical name
// with the same last word (longer than 2 characters) when exactly one
// canonical name has it; with several it is ambiguous and maps to nobody.
func buildAliases(batNames, bowlNames []string, dismissals []Dismissal) aliasMap {
	a := make(aliasMap, len(batNames)+len(bowlNames)+len(dismissals))
	canon := make([]string, 0, len(batNames)+len(bowlNames))
	for _, list := range [2][]string{batNames, bowlNames} {
		for _, n := range list {
			low := strings.ToLower(n)
			if _, ok := a[low]; !ok {
				canon = append(canon, n)
				a[low] = n
			}
		}
	}
	add := func(name string) {
		if name == "" {
			return
		}
		low := strings.ToLower(name)
		if _, ok := a[low]; ok {
			return
		}
		last := lastWord(low)
		if len(last) <= 2 {
			return
		}
		first, n := "", 0
		for _, cn := range canon {
			if strings.EqualFold(last, lastWord(cn)) {
				if n == 0 {
					first = cn
				}
				n++
			}
		}
		switch {
		case n == 1:
			a[low] = first
		case n > 1:
			a[low] = ""
		default:
			a[low] = name
		}
	}
	for _, d := range dismissals {
		add(d.Fielder)
		add(d.Bowler)
		add(d.Thrower)
		add(d.Assist)
	}
	return a
}

// resolve returns the canonical name; ok is false when the name is ambiguous.
func (a aliasMap) resolve(name string) (canonical string, ok bool) {
	c, found := a[strings.ToLower(name)]
	if !found {
		return name, true
	}
	if c == "" {
		return "", false
	}
	return c, true
}
