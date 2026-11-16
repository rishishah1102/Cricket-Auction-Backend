package scoring

import "strings"

// aliasMap maps lowercased name variants to the canonical scorecard name.
type aliasMap map[string]string

// buildAliases makes batter and bowler names canonical. A name used in an
// outdec with no exact (case-insensitive) match maps to the first canonical
// name with the same last word, when that word is longer than 2 characters.
func buildAliases(batNames, bowlNames []string, dismissals []Dismissal) aliasMap {
	a := make(aliasMap, len(batNames)+len(bowlNames)+len(dismissals))
	canon := make([]string, 0, len(batNames)+len(bowlNames))
	for _, n := range batNames {
		canon = append(canon, n)
		a[strings.ToLower(n)] = n
	}
	for _, n := range bowlNames {
		if _, ok := a[strings.ToLower(n)]; !ok {
			canon = append(canon, n)
			a[strings.ToLower(n)] = n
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
		for _, cn := range canon {
			if strings.EqualFold(last, lastWord(strings.ToLower(cn))) {
				a[low] = cn
				return
			}
		}
		a[low] = name
	}
	for _, d := range dismissals {
		add(d.Fielder)
		add(d.Bowler)
		add(d.Thrower)
		add(d.Assist)
	}
	return a
}

func (a aliasMap) resolve(name string) string {
	if c, ok := a[strings.ToLower(name)]; ok {
		return c
	}
	return name
}
