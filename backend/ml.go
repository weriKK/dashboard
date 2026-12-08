package backend

import (
	"math"
	"sort"
	"strings"
	"time"
	"unicode"
)

func ScoreItem(item *FeedItem) float64 {
	return tokenAffinityScore(Tokenize(item.Title))
}

// tokenAffinityScore computes the dot product between an item's tokens and
// the user's learned token preference weights. Higher means more relevant
// to what the user has clicked before.
func tokenAffinityScore(words []string) float64 {
	TokenWeightMu.RLock()
	defer TokenWeightMu.RUnlock()

	score := 0.0
	for _, w := range words {
		if weight, ok := TokenWeights[w]; ok {
			score += weight
		}
	}
	return score
}

// normalizedAffinityScore is tokenAffinityScore with document-frequency
// damping: tokens that appear in many recent titles ("update", "new", ...)
// carry little information, so their contribution is divided by
// 1 + sqrt(docFreq). Tokens absent from the cache (df == 0) keep full weight.
func normalizedAffinityScore(words []string, docFreq map[string]int) float64 {
	TokenWeightMu.RLock()
	defer TokenWeightMu.RUnlock()

	score := 0.0
	for _, w := range words {
		weight, ok := TokenWeights[w]
		if !ok {
			continue
		}
		score += weight / (1.0 + math.Sqrt(float64(docFreq[w])))
	}
	return score
}

// buildDocFrequency counts, per token, how many of the given items' titles
// contain it (each title counts at most once per token).
func buildDocFrequency(items []FeedItem) map[string]int {
	df := make(map[string]int)
	for _, item := range items {
		for _, w := range Tokenize(item.Title) { // Tokenize already dedupes
			df[w]++
		}
	}
	return df
}

// GetTopRatedItems returns strict top-N scored items globally across all feeds.
func GetTopRatedItems(limit int) []TopRatedItem {
	if limit <= 0 {
		return []TopRatedItem{}
	}

	TokenWeightMu.RLock()
	hasWeights := len(TokenWeights) > 0
	TokenWeightMu.RUnlock()
	if !hasWeights {
		return []TopRatedItem{}
	}

	allFeeds := GetAllFeeds()

	var allItems []FeedItem
	maxAgeHours := time.Duration(Cfg.ML.MaxItemAgeHours) * time.Hour
	now := time.Now()

	for _, group := range allFeeds {
		for _, item := range group.Items {
			if now.Sub(item.PublishedAt) <= maxAgeHours {
				allItems = append(allItems, item)
			}
		}
	}

	type scoredItem struct {
		item  FeedItem
		score float64
	}

	docFreq := buildDocFrequency(allItems)

	scored := make([]scoredItem, 0, len(allItems))
	for _, item := range allItems {
		scored = append(scored, scoredItem{item: item, score: normalizedAffinityScore(Tokenize(item.Title), docFreq)})
	}

	sort.Slice(scored, func(i, j int) bool {
		return scored[i].score > scored[j].score
	})

	if len(scored) > limit {
		scored = scored[:limit]
	}

	result := make([]TopRatedItem, 0, len(scored))
	for _, s := range scored {
		result = append(result, TopRatedItem{
			Link:  s.item.Link,
			Score: s.score,
		})
	}

	return result
}

// mlStopwords is the shared stopword list used by Tokenize.
var mlStopwords = map[string]bool{
	"the": true, "a": true, "an": true, "and": true, "or": true,
	"to": true, "in": true, "on": true, "at": true, "by": true,
	"for": true, "of": true, "with": true, "is": true, "are": true,
	"be": true, "it": true, "as": true, "was": true, "were": true,
}

// Tokenize splits text into meaningful, de-duplicated words.
// Unicode-aware: letters and digits of any script are kept (umlauts,
// CJK, etc.); only the ASCII stopword list is filtered.
func Tokenize(text string) []string {
	text = strings.ToLower(text)
	words := strings.FieldsFunc(text, func(r rune) bool {
		return !(unicode.IsLetter(r) || unicode.IsDigit(r))
	})

	seen := make(map[string]bool, len(words))
	filtered := make([]string, 0, len(words))
	for _, w := range words {
		if len([]rune(w)) > 2 && !mlStopwords[w] && !seen[w] {
			seen[w] = true
			filtered = append(filtered, w)
		}
	}
	return filtered
}
