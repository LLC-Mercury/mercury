package studio

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"mercury/internal/library/meta"
	"mercury/internal/llm"
)

// Knowledge connects an assistant to libraries: before each answer the
// question is searched there and the best passages go to the model.
type Knowledge struct {
	Libraries []string `json:"libraries"`
	// TopK and MinScore override the libraries' own search settings when set.
	TopK     int     `json:"top_k,omitempty"`
	MinScore float64 `json:"min_score,omitempty"`
	// Strict asks the model to answer only from the passages.
	Strict bool `json:"strict,omitempty"`
	// AsTool lets an agent search when it decides to, instead of searching
	// every question before the answer.
	AsTool bool `json:"as_tool,omitempty"`
	// Filter searches only documents whose metadata passes it.
	Filter *meta.Filter `json:"filter,omitempty"`
}

// Citation is a passage an answer was given with.
type Citation struct {
	N            int     `json:"n"`
	DocumentID   string  `json:"document_id"`
	DocumentName string  `json:"document_name"`
	LibraryID    string  `json:"library_id"`
	Page         int     `json:"page,omitempty"`
	Score        float64 `json:"score"`
	Content      string  `json:"content"`
}

// RetrieveOptions is one knowledge search. Zero TopK and MinScore take the
// libraries' own settings; a nil Filter searches every document.
type RetrieveOptions struct {
	Libraries []string
	Query     string
	TopK      int
	MinScore  float64
	Filter    *meta.Filter
}

// Retriever searches libraries. It is set at startup (the library package
// depends on this one, not the other way round).
type Retriever func(ctx context.Context, orbitID string, o RetrieveOptions) ([]Citation, error)

// retrieveOptions is what an assistant's knowledge settings search with.
func (k Knowledge) retrieveOptions(query string) RetrieveOptions {
	return RetrieveOptions{Libraries: k.Libraries, Query: query, TopK: k.TopK, MinScore: k.MinScore, Filter: k.Filter}
}

// SetRetriever connects library search.
func (s *Service) SetRetriever(r Retriever) { s.retriever = r }

// maxStoredExcerpt bounds a citation kept with a message.
const maxStoredExcerpt = 1200

// maxSearchQuery is how much of a query library search reads.
const maxSearchQuery = 2000

// knowledge searches the assistant's libraries and returns text to append
// to the system prompt, with the citations it refers to. A failed search
// never blocks the answer.
func (s *Service) knowledge(ctx context.Context, orbitID string, k Knowledge, query string, hist []llm.Message) (string, []Citation) {
	if len(k.Libraries) == 0 || s.retriever == nil {
		return "", nil
	}
	search := query
	// A short follow-up ("and how much is it?") is searched with the previous
	// question. The follow-up goes first and the previous one is trimmed, as
	// library search keeps only the first maxSearchQuery characters.
	if len(strings.Fields(query)) < 6 {
		for i := len(hist) - 1; i >= 0; i-- {
			if hist[i].Role == "user" {
				if room := maxSearchQuery - utf8.RuneCountInString(query) - 1; room > 0 {
					search = query + "\n" + truncateRunes(hist[i].Content, room)
				}
				break
			}
		}
	}
	cites, err := s.retriever(ctx, orbitID, k.retrieveOptions(search))
	if err != nil {
		cites = nil
	}
	var b strings.Builder
	b.WriteString("\n\n---\nReference passages from the knowledge base are below. Use them to answer and cite them inline as [1], [2].")
	if k.Strict {
		b.WriteString(" Answer only from these passages. If they do not contain the answer, say that the knowledge base has no information on it; do not guess.")
	} else {
		b.WriteString(" If they do not help with the question, answer as you normally would.")
	}
	if len(cites) == 0 {
		b.WriteString("\n\nNo relevant passages were found.")
		if !k.Strict {
			return "", nil
		}
		return b.String(), nil
	}
	b.WriteString("\n\n<passages>")
	for i := range cites {
		c := &cites[i]
		c.N = i + 1
		src := c.DocumentName
		if c.Page > 0 {
			src += fmt.Sprintf(", page %d", c.Page)
		}
		fmt.Fprintf(&b, "\n[%d] %s\n%s\n", c.N, src, c.Content)
	}
	b.WriteString("</passages>")
	for i := range cites {
		cites[i].Content = truncateRunes(cites[i].Content, maxStoredExcerpt)
	}
	return b.String(), cites
}

func (s *Service) validateKnowledge(ctx context.Context, orbitID string, k *Knowledge) error {
	seen := map[string]bool{}
	libs := k.Libraries[:0:0]
	for _, id := range k.Libraries {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		var n int
		if err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM libraries WHERE id = ? AND orbit_id = ?`, id, orbitID).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return validation("libraries", "invalid", "unknown library")
		}
		libs = append(libs, id)
	}
	if len(libs) > 10 {
		return validation("libraries", "too_many", "an assistant can use up to 10 libraries")
	}
	k.Libraries = libs
	if k.TopK < 0 || k.TopK > 20 {
		return validation("top_k", "invalid", "must be between 1 and 20")
	}
	if k.MinScore < 0 || k.MinScore > 1 {
		return validation("min_score", "invalid", "must be between 0 and 1")
	}
	if k.Filter.Empty() {
		k.Filter = nil
		return nil
	}
	return k.Filter.Validate()
}
