package library

import (
	"strings"
	"unicode"

	"github.com/kljensen/snowball/english"
	"github.com/kljensen/snowball/russian"
)

// Word search works on stems, so "доставки", "доставку" and "доставка"
// match each other. Russian and English are stemmed; other words are kept as is.

// maxTermRunes skips tokens that are not words (hashes, base64).
const maxTermRunes = 40

// terms returns the stems of text, space-separated, in order.
func terms(text string) []string {
	words := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	out := make([]string, 0, len(words))
	for _, w := range words {
		if n := len([]rune(w)); n == 0 || n > maxTermRunes || isLibraryTerm(w) {
			continue // a library's own marker must not come from a document's text
		}
		out = append(out, stem(w))
	}
	return out
}

func stem(w string) string {
	cyr, lat := 0, 0
	for _, r := range w {
		switch {
		case r >= 'а' && r <= 'я' || r == 'ё':
			cyr++
		case r >= 'a' && r <= 'z':
			lat++
		}
	}
	switch {
	case cyr > 0 && lat == 0:
		return russian.Stem(strings.ReplaceAll(w, "ё", "е"), false)
	case lat > 0 && cyr == 0 && len(w) > 2:
		return english.Stem(w, false)
	}
	return w
}

// libraryTerm marks a passage's library in the word index.
// isLibraryTerm reports whether w has the shape of a libraryTerm.
func isLibraryTerm(w string) bool {
	if len(w) != 35 || !strings.HasPrefix(w, "lib") {
		return false
	}
	for _, r := range w[3:] {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

func libraryTerm(libraryID string) string {
	return "lib" + strings.ReplaceAll(libraryID, "-", "")
}

// queryStems returns the distinct stems of a query that can help a search.
func queryStems(query string) []string {
	seen := map[string]bool{}
	var out []string
	for _, t := range terms(query) {
		if !seen[t] && !stopWords[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

// matchQuery builds an FTS5 query: any of the query's stems, inside the given libraries.
func matchQuery(query string, libraryIDs []string) string {
	return matchStems(queryStems(query), libraryIDs)
}

func matchStems(stems []string, libraryIDs []string) string {
	if len(stems) == 0 {
		return ""
	}
	words := make([]string, len(stems))
	for i, t := range stems {
		words[i] = `"` + t + `"`
	}
	libs := make([]string, len(libraryIDs))
	for i, id := range libraryIDs {
		libs[i] = libraryTerm(id)
	}
	return "(" + strings.Join(libs, " OR ") + ") AND (" + strings.Join(words, " OR ") + ")"
}

// ftsInsertSQL inserts a passage's terms into the word index: FTS5 takes the
// text as is, PostgreSQL turns it into a tsvector.
func (s *Service) ftsInsertSQL() string {
	if s.db.PG() {
		return `INSERT INTO passages_fts(rowid, terms) VALUES (?, to_tsvector('simple', ?))`
	}
	return `INSERT INTO passages_fts(rowid, terms) VALUES (?, ?)`
}

// matchTSQuery is matchQuery for PostgreSQL: a tsquery of the library markers
// and the query's stems, and a tsquery of the stems alone (for ranking).
func matchTSQuery(query string, libraryIDs []string) (match, words string) {
	return matchTSStems(queryStems(query), libraryIDs)
}

func matchTSStems(stems []string, libraryIDs []string) (match, words string) {
	if len(stems) == 0 {
		return "", ""
	}
	ws := make([]string, len(stems))
	for i, t := range stems {
		ws[i] = "'" + strings.ReplaceAll(t, "'", "''") + "'"
	}
	libs := make([]string, len(libraryIDs))
	for i, id := range libraryIDs {
		libs[i] = "'" + libraryTerm(id) + "'"
	}
	words = strings.Join(ws, " | ")
	return "(" + strings.Join(libs, " | ") + ") & (" + words + ")", words
}

// stopWords are stems too common to help a search.
var stopWords = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`и в во не что он на я с со как а то все она так его но да ты к у же вы за бы по только ее мне было вот от меня еще нет о из ему теперь когда даже ну вдруг ли если уже или ни быть был него до вас нибудь опять уж вам ведь там потом себя ничего ей может они тут где есть надо ней для мы тебя их чем была сам чтоб без будто чего раз тоже себе под будет ж тогда кто этот того потому этого какой совсем ним здесь этом один почти мой тем чтобы нее сейчас были куда зачем всех никогда можно при наконец два об другой хоть после над больше тот через эти нас про всего них какая много разве три эту моя впрочем хорошо свою этой перед иногда лучше чуть том нельзя такой им более всегда конечно всю между это как какие каким
the a an and or of to in on for is are was were be been it this that with as at by from not but what which who how can do does i you we they he she my your our their me`) {
		m[stem(w)] = true
	}
	return m
}()
