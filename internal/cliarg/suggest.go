package cliarg

// fx compares up to 64 bytes and keeps the first closest name on a tie.
func NearestName(word string, names []string, limit int) string {
	if len(word) > 64 {
		return ""
	}
	best := ""
	for _, name := range names {
		if len(name) > 64 || len(name) > len(word)+limit || len(word) > len(name)+limit {
			continue
		}
		var row [65]int
		for i := 0; i <= len(name); i++ {
			row[i] = i
		}
		for i := 0; i < len(word); i++ {
			diagonal := row[0]
			row[0] = i + 1
			for j := 1; j <= len(name); j++ {
				old := row[j]
				cost := diagonal
				if word[i] != name[j-1] {
					cost++
				}
				row[j] = min(old+1, row[j-1]+1, cost)
				diagonal = old
			}
		}
		if cost := row[len(name)]; cost <= limit {
			best = name
			if cost == 0 {
				break
			}
			limit = cost - 1
		}
	}
	return best
}
