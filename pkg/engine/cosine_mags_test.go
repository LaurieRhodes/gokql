package engine

import "testing"

// TestCosineSimilarityMagnitudes covers ADX's optional magnitude
// arguments: a supplied magnitude replaces the computed one.
func TestCosineSimilarityMagnitudes(t *testing.T) {
	for q, want := range map[string]string{
		// |a| = 5, |b| = 1, a.b = 3
		`print s = series_cosine_similarity(dynamic([3, 4]), dynamic([1, 0]))`:                "0.6",
		`print s = series_cosine_similarity(dynamic([3, 4]), dynamic([1, 0]), 5, 1)`:          "0.6",
		`print s = series_cosine_similarity(dynamic([3, 4]), dynamic([1, 0]), 1, 1)`:          "3",
		`print s = series_cosine_similarity(dynamic([3, 4]), dynamic([1, 0]), 10)`:            "0.3",
		`print s = series_cosine_similarity(dynamic([3, 4]), dynamic([1, 0]), real(null), 2)`: "0.3",
	} {
		tbl := queryResult(t, q)
		expectCell(t, tbl, 0, 0, want)
	}
}
