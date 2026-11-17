package schema

import "sort"

// closeMatches is difflib.get_close_matches(word, possibilities, n,
// cutoff): the possibilities whose SequenceMatcher ratio against word is at
// least cutoff, best first (ties: the larger string first, as heapq.nlargest
// on (score, x) orders them).
func closeMatches(word string, possibilities []string, n int, cutoff float64) []string {
	type scored struct {
		score float64
		s     string
	}
	b := []rune(word)
	b2j := indexB(b)
	var res []scored
	for _, x := range possibilities {
		if r := ratio([]rune(x), b, b2j); r >= cutoff {
			res = append(res, scored{r, x})
		}
	}
	sort.SliceStable(res, func(i, j int) bool {
		if res[i].score != res[j].score {
			return res[i].score > res[j].score
		}
		return res[i].s > res[j].s
	})
	if len(res) > n {
		res = res[:n]
	}
	out := make([]string, len(res))
	for i, r := range res {
		out[i] = r.s
	}
	return out
}

// indexB is SequenceMatcher.__chain_b without a junk function: positions
// of each element of b, minus the "popular" ones when b has 200+ elements.
func indexB(b []rune) map[rune][]int {
	b2j := map[rune][]int{}
	for i, r := range b {
		b2j[r] = append(b2j[r], i)
	}
	if n := len(b); n >= 200 {
		ntest := n/100 + 1
		for r, idx := range b2j {
			if len(idx) > ntest {
				delete(b2j, r)
			}
		}
	}
	return b2j
}

// ratio is SequenceMatcher(None, a, b).ratio().
func ratio(a, b []rune, b2j map[rune][]int) float64 {
	total := len(a) + len(b)
	if total == 0 {
		return 1
	}
	return 2 * float64(matched(a, b, b2j, 0, len(a), 0, len(b))) / float64(total)
}

// matched is the total size of get_matching_blocks over a[alo:ahi] and
// b[blo:bhi].
func matched(a, b []rune, b2j map[rune][]int, alo, ahi, blo, bhi int) int {
	i, j, k := longestMatch(a, b, b2j, alo, ahi, blo, bhi)
	if k == 0 {
		return 0
	}
	n := k
	if alo < i && blo < j {
		n += matched(a, b, b2j, alo, i, blo, j)
	}
	if i+k < ahi && j+k < bhi {
		n += matched(a, b, b2j, i+k, ahi, j+k, bhi)
	}
	return n
}

// longestMatch is find_longest_match (no junk; popular elements are
// absorbed by the extension loops).
func longestMatch(a, b []rune, b2j map[rune][]int, alo, ahi, blo, bhi int) (int, int, int) {
	besti, bestj, bestsize := alo, blo, 0
	j2len := map[int]int{}
	for i := alo; i < ahi; i++ {
		next := map[int]int{}
		for _, j := range b2j[a[i]] {
			if j < blo {
				continue
			}
			if j >= bhi {
				break
			}
			k := j2len[j-1] + 1
			next[j] = k
			if k > bestsize {
				besti, bestj, bestsize = i-k+1, j-k+1, k
			}
		}
		j2len = next
	}
	for besti > alo && bestj > blo && a[besti-1] == b[bestj-1] {
		besti, bestj, bestsize = besti-1, bestj-1, bestsize+1
	}
	for besti+bestsize < ahi && bestj+bestsize < bhi && a[besti+bestsize] == b[bestj+bestsize] {
		bestsize++
	}
	return besti, bestj, bestsize
}
