package schema

// CloseMatchesForTest exposes closeMatches with probatio's parameters.
func CloseMatchesForTest(word string, pool []string) []string {
	return closeMatches(word, pool, 3, 0.7)
}
