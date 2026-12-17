package library

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"

	"mercury/internal/identity"
	"mercury/internal/library/extract"
	"mercury/internal/llm"
)

// SplitParents cuts a document into parents and each parent into children.
// Children follow the plain settings (MaxTokens, Overlap, Separator) and
// keep their own page numbers; a parent takes the page it starts on.
func SplitParents(doc *extract.Doc, set ChunkSettings) []Chunk {
	set = set.normalized()
	par := set.Parent
	child := set
	child.Mode, child.Parent = ModePlain, ParentSettings{}

	var pieces []piece
	for _, p := range doc.Pages {
		text := set.clean(p.Text)
		if text == "" {
			continue
		}
		parts := []string{text}
		if par.Separator != "" {
			parts = strings.Split(text, strings.ReplaceAll(par.Separator, `\n`, "\n"))
		}
		for _, part := range parts {
			part = strings.TrimSpace(part)
			if part != "" {
				pieces = append(pieces, parentPieces(p.Number, part, par)...)
			}
			if par.Separator != "" {
				pieces = append(pieces, piece{hardBreak: true})
			}
		}
		// Pages do not cut parents: a section may run across a page break.
		if len(pieces) > 0 && !pieces[len(pieces)-1].hardBreak {
			pieces[len(pieces)-1].text += "\n\n"
		}
	}

	var out []Chunk
	for _, group := range packParents(pieces, par) {
		// Children are cut from the parent's own pages, so they keep their page.
		var pages []extract.Page
		var b strings.Builder
		for _, pc := range group {
			b.WriteString(pc.text)
			if n := len(pages); n > 0 && pages[n-1].Number == pc.page {
				pages[n-1].Text += pc.text
			} else {
				pages = append(pages, extract.Page{Number: pc.page, Text: pc.text})
			}
		}
		content := strings.TrimSpace(b.String())
		if content == "" || !hasLetters(content) {
			continue
		}
		children := Split(&extract.Doc{Pages: pages}, child)
		if len(children) == 0 {
			continue
		}
		out = append(out, Chunk{Page: group[0].page, Content: content, Tokens: llm.EstimateTokens(content), Children: children})
	}
	return out
}

// reHeading finds the start of a Markdown heading line.
var reHeading = regexp.MustCompile(`(?m)^#{1,6}[ \t]`)

// parentPieces cuts one page part into pieces no longer than a parent.
// In paragraph mode a piece is a paragraph and a heading starts a new one.
func parentPieces(page int, text string, par ParentSettings) []piece {
	var paras []string
	if par.By == "whole" {
		paras = []string{text}
	} else {
		for _, block := range strings.SplitAfter(text, "\n\n") {
			// a heading glued to the previous line still opens a section
			idx := reHeading.FindAllStringIndex(block, -1)
			last := 0
			for _, m := range idx {
				if m[0] > last {
					paras = append(paras, block[last:m[0]])
				}
				last = m[0]
			}
			paras = append(paras, block[last:])
		}
	}
	var out []piece
	for _, para := range paras {
		if strings.TrimSpace(para) == "" {
			continue
		}
		heading := par.By != "whole" && reHeading.MatchString(para)
		for i, s := range splitRecursive(para, par.MaxTokens, separators) {
			if strings.TrimSpace(s) == "" {
				continue
			}
			out = append(out, piece{page: page, text: s, tokens: llm.EstimateTokens(s), heading: heading && i == 0})
		}
	}
	return out
}

// packParents groups pieces into parents up to the parent size. In
// paragraph mode a heading always opens a new parent, so a parent is a
// section (or a part of a long one); a parent never ends on a bare heading.
func packParents(pieces []piece, par ParentSettings) [][]piece {
	var out [][]piece
	var cur []piece
	tokens := 0
	flush := func() {
		if len(cur) > 0 {
			out = append(out, cur)
		}
		cur, tokens = nil, 0
	}
	for _, p := range pieces {
		if p.hardBreak {
			flush()
			continue
		}
		full := tokens+p.tokens > par.MaxTokens
		if len(cur) > 0 && (full || (p.heading && par.By == "paragraph")) {
			var carry []piece
			if last := cur[len(cur)-1]; last.heading && len(cur) > 1 && last.tokens+p.tokens <= par.MaxTokens {
				carry, cur = []piece{last}, cur[:len(cur)-1]
			}
			flush()
			cur = carry
			for _, c := range carry {
				tokens += c.tokens
			}
		}
		cur = append(cur, p)
		tokens += p.tokens
	}
	flush()
	return out
}

// parentRows flattens parents into child rows that point at them.
func parentRows(parents []Chunk) ([]Chunk, []passageRow) {
	var rows []passageRow
	for i := range parents {
		for _, c := range parents[i].Children {
			rows = append(rows, passageRow{Chunk: c, hash: hashText(c.Content), parent: i + 1})
		}
		parents[i].Children = nil
	}
	return parents, rows
}

// widenForParents is how many children a search keeps before withParents
// folds children of one parent together: three per wanted parent when a
// library has parents, so top_k parents still come back.
func widenForParents(libs []*Library, topK int) int {
	for _, l := range libs {
		if l.Chunks.Mode != ModePlain {
			return min(topK*3, 60)
		}
	}
	return topK
}

// withParents gives the model the parent of each child hit: Content becomes
// the parent's text and Match the child's that matched. Of several hits
// with one parent only the best stays. It returns at most topK hits.
func (s *Service) withParents(ctx context.Context, hits []Hit, topK int) []Hit {
	if len(hits) > 0 {
		ids := make([]any, len(hits))
		for i, h := range hits {
			ids[i] = h.PassageID
		}
		type parent struct {
			id      int64
			content string
		}
		found := map[int64]parent{}
		//nolint:gosec // only placeholders and fixed identifiers are concatenated; values are bound arguments
		rows, err := s.db.R.QueryContext(ctx, `SELECT p.id, pp.id, pp.content FROM passages p JOIN passage_parents pp ON pp.id = p.parent_id
			WHERE p.id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")+`)`, ids...)
		if err == nil {
			for rows.Next() {
				var id int64
				var p parent
				if err = rows.Scan(&id, &p.id, &p.content); err != nil {
					break
				}
				found[id] = p
			}
			_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
		}
		if err != nil {
			s.opt.Log.Warn("load parents", "err", err)
		}
		if len(found) > 0 {
			seen := map[int64]bool{}
			out := hits[:0]
			for _, h := range hits {
				if p, ok := found[h.PassageID]; ok {
					if seen[p.id] {
						continue
					}
					seen[p.id] = true
					h.ParentID, h.Match, h.Content = p.id, h.Content, p.content
				}
				out = append(out, h)
			}
			hits = out
		}
	}
	if len(hits) > topK {
		hits = hits[:topK]
	}
	return hits
}

// Parent is a stored parent passage with the number of its children.
type Parent struct {
	ID       int64  `json:"id"`
	Position int    `json:"position"`
	Page     int    `json:"page"`
	Content  string `json:"content"`
	Tokens   int    `json:"tokens"`
	Children int    `json:"children"`
	// FirstChild is the position of its first child, so a console can page
	// through the children with ListPassages.
	FirstChild int `json:"first_child"`
}

const parentSelect = `SELECT pp.id, pp.position, pp.page, pp.content, pp.tokens,
	(SELECT COUNT(*) FROM passages c WHERE c.parent_id = pp.id),
	(SELECT COALESCE(MIN(c.position), 0) FROM passages c WHERE c.parent_id = pp.id)
	FROM passage_parents pp`

func scanParent(row interface{ Scan(...any) error }) (*Parent, error) {
	var p Parent
	err := row.Scan(&p.ID, &p.Position, &p.Page, &p.Content, &p.Tokens, &p.Children, &p.FirstChild)
	return &p, err
}

// ListParents pages through a document's parents.
func (s *Service) ListParents(ctx context.Context, orbitID, libraryID, documentID, actor string, offset, limit int) ([]Parent, int, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, 0, err
	}
	if _, err := s.document(ctx, s.db.R, orbitID, libraryID, documentID); err != nil {
		return nil, 0, err
	}
	limit = min(max(limit, 1), 100)
	offset = max(offset, 0)
	var total int
	if err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM passage_parents WHERE document_id = ?`, documentID).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.R.QueryContext(ctx, parentSelect+` WHERE pp.document_id = ? ORDER BY pp.position LIMIT ? OFFSET ?`, documentID, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	out := []Parent{}
	for rows.Next() {
		p, err := scanParent(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *p)
	}
	return out, total, rows.Err()
}

// UpdateParent changes a parent's text. Parents are not embedded, so the
// new text is what the model gets from the next search, at no cost.
func (s *Service) UpdateParent(ctx context.Context, orbitID, libraryID, documentID, actor string, id int64, content string) (*Parent, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	d, err := s.document(ctx, s.db.R, orbitID, libraryID, documentID)
	if err != nil {
		return nil, err
	}
	if d.indexing() {
		return nil, validation("document", "indexing", "the document is being indexed; edit it when indexing finishes")
	}
	text := strings.TrimSpace(content)
	switch {
	case text == "":
		return nil, validation("content", "required", "passage text is required")
	case utf8.RuneCountInString(text) > 40000:
		return nil, validation("content", "too_long", "passage is longer than 40000 characters")
	}
	res, err := s.db.W.ExecContext(ctx, `UPDATE passage_parents SET content = ?, tokens = ? WHERE id = ? AND document_id = ?`,
		text, llm.EstimateTokens(text), id, documentID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, identity.ErrNotFound
	}
	p, err := scanParent(s.db.R.QueryRowContext(ctx, parentSelect+` WHERE pp.id = ?`, id))
	return p, notFound(err)
}

// previewChunks cuts a document as indexing would, without a model: a Q&A
// library shows the passages questions will be written for, an imported
// Q&A file its pairs.
func (s *Service) previewChunks(ctx context.Context, d *Document, set ChunkSettings) ([]Chunk, error) {
	if kind, err := s.documentKind(ctx, d.ID); err != nil {
		return nil, err
	} else if kind == kindQA {
		pairs, err := s.importedPairs(d)
		if err != nil {
			return nil, err
		}
		return pairChunks(pairs, set.normalized().QA.Language), nil
	}
	doc, err := s.extract(d)
	if err != nil {
		return nil, err
	}
	if set.Mode == ModeParentChild {
		return SplitParents(doc, set), nil
	}
	return Split(doc, set), nil
}

// documentKind is ” for a file or kindQA for an imported Q&A file.
func (s *Service) documentKind(ctx context.Context, id string) (string, error) {
	var kind string
	err := s.db.R.QueryRowContext(ctx, `SELECT kind FROM documents WHERE id = ?`, id).Scan(&kind)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errStale
	}
	return kind, err
}
