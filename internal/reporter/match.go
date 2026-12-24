package reporter

import (
	"math"
	"regexp"
	"slices"
	"strings"
)

var (
	word      = regexp.MustCompile(`[a-z0-9]+`)
	lineBreak = regexp.MustCompile(`\r\n|\r|\n`)
	matchStop = strings.Fields("the and then that this with for from into screen displayed tap verify appears its not are was if is it on of to in a an or by at as be")
)

func words(text string) map[string]bool {
	set := map[string]bool{}
	for _, w := range word.FindAllString(strings.ToLower(text), -1) {
		if len(w) > 1 && !slices.Contains(matchStop, w) {
			set[w] = true
		}
	}
	return set
}

// instructionLines finds which lines of a test's instructions a plan step came from, by shared words: the best match,
// plus any nearly as good (at most three).
// shortcut: word overlap, since plans don't record their source lines; have the planner store them when this picks wrong.
func instructionLines(lines []string, stepText string) []int {
	wanted := words(stepText)
	scores, order, best := make([]float64, len(lines)), make([]int, len(lines)), 0.0
	for i, line := range lines {
		order[i] = i
		w, shared := words(line), 0.0
		for x := range w {
			if wanted[x] {
				shared++
			}
		}
		if len(w) > 0 {
			// Discounted for long lines so a paragraph doesn't win on size alone.
			scores[i] = shared / math.Sqrt(float64(len(w)))
		}
		best = max(best, scores[i])
	}
	if best < 1 {
		return nil
	}
	order = slices.DeleteFunc(order, func(i int) bool { return scores[i] < best*0.85 })
	slices.SortStableFunc(order, func(a, b int) int {
		if scores[a] > scores[b] {
			return -1
		} else if scores[a] < scores[b] {
			return 1
		}
		return 0
	})
	return order[:min(len(order), 3)]
}
