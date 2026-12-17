package library

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"mercury/internal/identity"
	"mercury/internal/library/meta"
)

// GetDocument returns one document. Viewers may read documents.
func (s *Service) GetDocument(ctx context.Context, orbitID, libraryID, id, actor string) (*Document, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	return s.document(ctx, s.db.R, orbitID, libraryID, id)
}

// DocumentInput changes a document. Nil fields stay as they are.
type DocumentInput struct {
	// Metadata replaces the keys people set. Reserved keys (source, url,
	// title) belong to sources: they are kept as stored and ignored here.
	Metadata *map[string]any `json:"metadata"`
}

// UpdateDocument changes a document's metadata. Editors and above may.
// Metadata is read at search time, so nothing is reindexed.
func (s *Service) UpdateDocument(ctx context.Context, orbitID, libraryID, id, actor string, in DocumentInput) (*Document, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	d, err := s.document(ctx, s.db.R, orbitID, libraryID, id)
	if err != nil {
		return nil, err
	}
	if in.Metadata == nil {
		return d, nil
	}
	next := map[string]any{}
	for k, v := range *in.Metadata {
		if !meta.IsReserved(k) {
			next[k] = v
		}
	}
	if err := meta.Check(next); err != nil {
		return nil, err
	}
	for k, v := range d.Metadata {
		if meta.IsReserved(k) {
			next[k] = v
		}
	}
	if len(next) > meta.MaxKeys {
		return nil, validation("metadata", "too_many", fmt.Sprintf("a document can have up to %d metadata keys", meta.MaxKeys))
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return nil, err
	}
	if _, err := s.db.W.ExecContext(ctx, `UPDATE documents SET metadata_json = ?, updated_at = ? WHERE id = ?`,
		string(raw), s.opt.Now().UnixMilli(), id); err != nil {
		return nil, err
	}
	d, err = s.document(ctx, s.db.R, orbitID, libraryID, id)
	if err == nil {
		s.opt.Notify(orbitID, "document.updated", d)
	}
	return d, err
}

// MetadataKey describes a key the library's documents use, for filter pickers.
type MetadataKey struct {
	Key string `json:"key"`
	// Type is string, number, boolean or mixed.
	Type     string `json:"type"`
	Count    int    `json:"count"`
	Examples []any  `json:"examples"`
	// Builtin keys every document has; Reserved keys are set by sources.
	Builtin  bool `json:"builtin,omitempty"`
	Reserved bool `json:"reserved,omitempty"`
}

const maxExamples = 5

// MetadataKeys lists the metadata keys of a library's documents, built-in
// keys first, then by how many documents use them.
func (s *Service) MetadataKeys(ctx context.Context, orbitID, libraryID, actor string) ([]MetadataKey, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	lib, err := s.library(ctx, orbitID, libraryID)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT name, metadata_json FROM documents WHERE library_id = ? ORDER BY created_at DESC`, libraryID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	byKey := map[string]*MetadataKey{}
	seen := map[string]map[string]bool{}
	var names []any
	for rows.Next() {
		var name, raw string
		if err := rows.Scan(&name, &raw); err != nil {
			return nil, err
		}
		if len(names) < maxExamples {
			names = append(names, name)
		}
		for k, v := range meta.Parse(raw) {
			mk := byKey[k]
			if mk == nil {
				mk = &MetadataKey{Key: k, Type: typeOf(v), Examples: []any{}, Reserved: meta.IsReserved(k)}
				byKey[k] = mk
				seen[k] = map[string]bool{}
			}
			mk.Count++
			if t := typeOf(v); t != mk.Type {
				mk.Type = "mixed"
			}
			ex, _ := json.Marshal(v)
			if len(mk.Examples) < maxExamples && !seen[k][string(ex)] {
				seen[k][string(ex)] = true
				mk.Examples = append(mk.Examples, v)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := []MetadataKey{
		{Key: meta.KeyDocumentName, Type: "string", Count: lib.Documents, Examples: append([]any{}, names...), Builtin: true},
		{Key: meta.KeyUploadedAt, Type: "number", Count: lib.Documents, Examples: []any{}, Builtin: true},
		{Key: meta.KeyDocumentID, Type: "string", Count: lib.Documents, Examples: []any{}, Builtin: true},
	}
	keys := make([]*MetadataKey, 0, len(byKey))
	for _, mk := range byKey {
		keys = append(keys, mk)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Count != keys[j].Count {
			return keys[i].Count > keys[j].Count
		}
		return keys[i].Key < keys[j].Key
	})
	for _, mk := range keys {
		out = append(out, *mk)
	}
	return out, nil
}

func typeOf(v any) string {
	switch v.(type) {
	case float64:
		return "number"
	case bool:
		return "boolean"
	case string:
		return "string"
	}
	return "mixed"
}
