package catalogue

import (
	"slices"
	"strings"
	"unicode"
)

// Words that say nothing in a shop for cats. PostgreSQL knows the others, like
// "the" and "for".
var filler = []string{"cat", "cats", "something"}

const (
	maxWords  = 30 // of a search. The others are only work for the database
	maxLength = 50 // of a word
)

// toQuery turns what somebody has typed into a query for PostgreSQL.
//
// One word that matches is enough, because assistants send whole sentences, and
// the ranking brings the best products to the top. PostgreSQL knows the endings
// of English words. In addition, a word matches if another one begins with it, so
// that "feed" finds a feeder.
func toQuery(text string) string {
	text = strings.NewReplacer("'", "", "\u2019", "", "\u00b4", "", "`", "").Replace(strings.ToLower(text)) // cat's is one word
	var words []string
	for _, word := range strings.FieldsFunc(text, func(r rune) bool { return !inWord(r) && !strings.ContainsRune("-._", r) }) {
		parts := strings.FieldsFunc(word, func(r rune) bool { return !inWord(r) })
		if strings.ContainsFunc(word, unicode.IsDigit) {
			parts = []string{strings.Join(parts, " ")} // one after the other, as in the id MU-111
		}
		words = append(words, parts...)
	}
	words = slices.DeleteFunc(words, func(w string) bool { return slices.Contains(filler, w) })
	for i, word := range words {
		letters := []rune(word)
		words[i] = "'" + string(letters[:min(len(letters), maxLength)]) + "'"
		if len(letters) > 3 { // or a mat would find a match, and dry a drink
			words[i] += ":*"
		}
	}
	return strings.Join(words[:min(len(words), maxWords)], " | ")
}

// inWord is also true for vowel signs, but not for the signs that only change how
// an emoji looks.
func inWord(r rune) bool {
	return unicode.In(r, unicode.L, unicode.Mn, unicode.Mc, unicode.Nd) && !unicode.Is(unicode.Variation_Selector, r)
}
