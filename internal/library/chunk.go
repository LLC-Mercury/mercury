package library

import (
	"regexp"
	"strings"
	"unicode"

	"mercury/internal/library/extract"
	"mercury/internal/llm"
)

// Library structure modes (ChunkSettings.Mode).
const (
	// ModePlain cuts documents into passages that are searched and given to the model.
	ModePlain = "plain"
	// ModeParentChild searches small child passages but gives the model the
	// larger parent (a section, or the whole document) each one came from.
	ModeParentChild = "parent_child"
	// ModeQA has a chat model write question-answer pairs for each passage;
	// questions are searched, the pair is given to the model.
	ModeQA = "qa"
)

// ChunkSettings control how documents are cut into passages.
type ChunkSettings struct {
	// Mode is plain, parent_child or qa; see the Mode constants.
	Mode string `json:"mode"`
	// MaxTokens is the largest passage; Overlap repeats the end of one
	// passage at the start of the next so a thought cut in two is still found.
	// In parent_child mode they describe the children.
	MaxTokens int `json:"max_tokens"`
	Overlap   int `json:"overlap"`
	// Separator, if set, cuts there first (for example "###" or "\n\n\n").
	Separator   string `json:"separator"`
	RemoveLinks bool   `json:"remove_links"`
	// Parent is set in parent_child mode, QA in qa mode.
	Parent ParentSettings `json:"parent,omitzero"`
	QA     QASettings     `json:"qa,omitzero"`

	// noClean says the text was cleaned already (by a pipeline's clean step);
	// splitting then only trims it.
	noClean bool
}

// clean prepares one page's text for cutting.
func (c ChunkSettings) clean(s string) string {
	if c.noClean {
		return strings.TrimSpace(s)
	}
	return Clean(s, c.RemoveLinks)
}

// ParentSettings describe the parents of parent_child mode.
type ParentSettings struct {
	// By is "paragraph" (sections cut at blank lines and headings, merged up
	// to MaxTokens) or "whole" (the whole document, cut only when longer).
	By        string `json:"by"`
	MaxTokens int    `json:"max_tokens"`
	Separator string `json:"separator"`
}

// QASettings choose the chat model that writes question-answer pairs.
type QASettings struct {
	CredentialID string `json:"credential_id"`
	Model        string `json:"model"`
	// Language is auto (the passage's own), ru or en.
	Language string `json:"language"`
	// PerChunk is how many pairs to ask for per passage, 1..10.
	PerChunk int `json:"per_chunk"`
}

// DefaultChunks suits most documents and embedding models.
var DefaultChunks = ChunkSettings{Mode: ModePlain, MaxTokens: 400, Overlap: 50}

// DefaultParent is what parent_child mode starts with.
var DefaultParent = ParentSettings{By: "paragraph", MaxTokens: 1500}

func (c ChunkSettings) normalized() ChunkSettings {
	if c.MaxTokens <= 0 {
		c.MaxTokens = DefaultChunks.MaxTokens
	}
	c.MaxTokens = min(max(c.MaxTokens, 50), 2000)
	switch c.Mode {
	case ModeParentChild:
		c.QA = QASettings{}
		if c.Parent.By != "whole" {
			c.Parent.By = DefaultParent.By
		}
		if c.Parent.MaxTokens <= 0 {
			c.Parent.MaxTokens = DefaultParent.MaxTokens
		}
		c.Parent.MaxTokens = min(max(c.Parent.MaxTokens, 300), 4000)
		c.MaxTokens = min(c.MaxTokens, c.Parent.MaxTokens)
	case ModeQA:
		c.Parent = ParentSettings{}
		switch c.QA.Language {
		case "ru", "en":
		default:
			c.QA.Language = "auto"
		}
		if c.QA.PerChunk <= 0 {
			c.QA.PerChunk = 5
		}
		c.QA.PerChunk = min(c.QA.PerChunk, 10)
	default:
		c.Mode = ModePlain
		c.Parent, c.QA = ParentSettings{}, QASettings{}
	}
	c.Overlap = min(max(c.Overlap, 0), c.MaxTokens/2)
	return c
}

// Chunk is one passage before it is stored.
type Chunk struct {
	Page    int    `json:"page"`
	Content string `json:"content"`
	Tokens  int    `json:"tokens"`
	// Children are set on a parent in a preview.
	Children []Chunk `json:"children,omitempty"`
}

var (
	reHyphen   = regexp.MustCompile(`(\p{L})-\n(\p{Ll})`)
	reSpaces   = regexp.MustCompile(`[ \t\x{00A0}\x{2000}-\x{200B}\x{3000}]+`)
	reBlank    = regexp.MustCompile(`\n[ \t]*\n(?:[ \t]*\n)+`)
	reLineEnd  = regexp.MustCompile(` +\n`)
	reLinks    = regexp.MustCompile(`https?://\S+|www\.\S+`)
	reEmails   = regexp.MustCompile(`[\w.+-]+@[\w-]+\.[\w.-]+`)
	reControls = regexp.MustCompile(`[\x00-\x08\x0B\x0C\x0E-\x1F\x7F\x{FEFF}\x{FFFD}]`)
)

// Clean normalizes extracted text: line endings, control characters,
// repeated spaces and blank lines, words hyphenated across lines.
func Clean(s string, removeLinks bool) string {
	return cleanText(s, cleanOpts{urls: removeLinks, emails: removeLinks, whitespace: true})
}

// cleanOpts say what cleanText does besides the basics (line endings,
// control characters, words hyphenated across lines), which always happen.
type cleanOpts struct {
	urls, emails bool
	// whitespace collapses repeated spaces and blank lines.
	whitespace bool
	// rules run after links and emails are gone, before whitespace is collapsed.
	rules []cleanRule
}

type cleanRule struct {
	re      *regexp.Regexp
	replace string
}

func cleanText(s string, o cleanOpts) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = reControls.ReplaceAllString(s, "")
	s = reHyphen.ReplaceAllString(s, "$1$2")
	if o.urls {
		s = reLinks.ReplaceAllString(s, "")
	}
	if o.emails {
		s = reEmails.ReplaceAllString(s, "")
	}
	for _, r := range o.rules {
		s = r.re.ReplaceAllString(s, r.replace)
	}
	if o.whitespace {
		s = reSpaces.ReplaceAllString(s, " ")
		s = reLineEnd.ReplaceAllString(s, "\n")
		s = reBlank.ReplaceAllString(s, "\n\n")
	}
	return strings.TrimSpace(s)
}

// Split cleans a document and cuts it into passages no longer than
// MaxTokens, preferring paragraph, then line, then sentence boundaries.
func Split(doc *extract.Doc, set ChunkSettings) []Chunk {
	set = set.normalized()
	var pieces []piece
	for _, p := range doc.Pages {
		text := set.clean(p.Text)
		if text == "" {
			continue
		}
		var parts []string
		if set.Separator != "" {
			sep := strings.ReplaceAll(set.Separator, `\n`, "\n")
			parts = strings.Split(text, sep)
		} else {
			parts = []string{text}
		}
		for _, part := range parts {
			for _, s := range splitRecursive(strings.TrimSpace(part), set.MaxTokens, separators) {
				if strings.TrimSpace(s) != "" {
					pieces = append(pieces, piece{page: p.Number, text: s, tokens: llm.EstimateTokens(s)})
				}
			}
			if set.Separator != "" {
				pieces = append(pieces, piece{hardBreak: true})
			}
		}
		// A new page is a soft boundary: passages may continue across it,
		// but its last word must not run into the next page's first.
		if len(pieces) > 0 && !pieces[len(pieces)-1].hardBreak {
			pieces[len(pieces)-1].text += "\n\n"
		}
	}
	return merge(pieces, set)
}

type piece struct {
	page      int
	text      string
	tokens    int
	hardBreak bool
	heading   bool // starts with a Markdown heading (parent splitting)
}

// separators go from the strongest boundary to the weakest; each keeps
// its delimiter at the end of the left part.
var separators = []string{"\n\n", "\n", ". ", "! ", "? ", "; ", ", ", " "}

func splitRecursive(text string, maxTokens int, seps []string) []string {
	if llm.EstimateTokens(text) <= maxTokens {
		return []string{text}
	}
	if len(seps) == 0 {
		return hardCut(text, maxTokens)
	}
	sep := seps[0]
	parts := strings.SplitAfter(text, sep)
	if len(parts) == 1 {
		return splitRecursive(text, maxTokens, seps[1:])
	}
	var out []string
	for _, p := range parts {
		if llm.EstimateTokens(p) > maxTokens {
			out = append(out, splitRecursive(p, maxTokens, seps[1:])...)
		} else {
			out = append(out, p)
		}
	}
	return out
}

// hardCut splits text with no usable boundary (a long URL, a hash) by size.
func hardCut(text string, maxTokens int) []string {
	runes := []rune(text)
	size := max(maxTokens*3, 1)
	var out []string
	for len(runes) > 0 {
		n := min(size, len(runes))
		out = append(out, string(runes[:n]))
		runes = runes[n:]
	}
	return out
}

// merge packs pieces into passages up to MaxTokens, carrying the last
// pieces (up to Overlap tokens) into the next passage.
func merge(pieces []piece, set ChunkSettings) []Chunk {
	var out []Chunk
	var cur []piece
	tokens := 0
	emit := func() {
		var b strings.Builder
		for _, p := range cur {
			b.WriteString(p.text)
		}
		text := strings.TrimSpace(b.String())
		if text != "" && hasLetters(text) {
			out = append(out, Chunk{Page: cur[0].page, Content: text, Tokens: llm.EstimateTokens(text)})
		}
	}
	for _, p := range pieces {
		if p.hardBreak {
			if len(cur) > 0 {
				emit()
			}
			cur, tokens = nil, 0
			continue
		}
		if tokens+p.tokens > set.MaxTokens && len(cur) > 0 {
			emit()
			// keep a tail for overlap, but never the whole passage
			var keep []piece
			kept := 0
			for i := len(cur) - 1; i > 0; i-- {
				if kept+cur[i].tokens > set.Overlap {
					break
				}
				kept += cur[i].tokens
				keep = append([]piece{cur[i]}, keep...)
			}
			if kept+p.tokens > set.MaxTokens {
				keep, kept = nil, 0
			}
			cur, tokens = keep, kept
		}
		cur = append(cur, p)
		tokens += p.tokens
	}
	if len(cur) > 0 {
		emit()
	}
	return out
}

func hasLetters(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return true
		}
	}
	return false
}
