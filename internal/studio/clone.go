package studio

import (
	"bytes"
	"context"
	"io"

	"mercury/internal/identity"
)

// Making a copy of an assistant (a blueprint import, a template, "duplicate")
// must keep what makes the app what it is: its kind, and the settings only
// that kind has. CreateAssistant alone makes a plain assistant, and
// UpdateAssistant never changes the kind, so every path that builds an app from
// a full config goes through CreateFromConfig.

// CreateFromConfig makes an assistant of the config's kind (an ordinary
// assistant, an agent or a text generator) with that config. The config is the
// draft: nothing is published.
func (s *Service) CreateFromConfig(ctx context.Context, orbitID, actor, name string, cfg Config) (*Assistant, error) {
	var a *Assistant
	var err error
	switch cfg.Kind {
	case "":
		a, err = s.CreateAssistant(ctx, orbitID, actor, name)
	case KindAgent:
		in := AgentInput{Name: name}
		if p := cfg.Profile; p != nil {
			in.Role, in.Description, in.Icon = p.Role, p.Description, p.Icon
		}
		a, err = s.CreateAgent(ctx, orbitID, actor, in)
	case KindCompletion:
		in := TextGenInput{Name: name}
		if p := cfg.Profile; p != nil {
			in.Description, in.Icon = p.Description, p.Icon
		}
		a, err = s.CreateTextGenerator(ctx, orbitID, actor, in)
	default:
		return nil, validation("kind", "invalid", "unknown kind")
	}
	if err != nil {
		return nil, err
	}
	out, err := s.UpdateAssistant(ctx, orbitID, actor, a.ID, a.Name, cfg)
	if err != nil {
		_ = s.DeleteAssistant(ctx, orbitID, actor, a.ID)
		return nil, err
	}
	return out, nil
}

// CopyAgentFiles attaches copies of one agent's files to another agent of the
// same orbit (their originals are copied in blob storage too). It returns how
// many files were copied.
func (s *Service) CopyAgentFiles(ctx context.Context, orbitID, actor, fromID, toID string) (int, error) {
	if err := s.editableAgent(ctx, orbitID, actor, fromID, identity.RoleEditor); err != nil {
		return 0, err
	}
	if err := s.editableAgent(ctx, orbitID, actor, toID, identity.RoleEditor); err != nil {
		return 0, err
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT name, size, blob_key, content FROM agent_files WHERE assistant_id = ? ORDER BY created_at`, fromID)
	if err != nil {
		return 0, err
	}
	type row struct {
		name, key, text string
		size            int64
	}
	var list []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.name, &r.size, &r.key, &r.text); err != nil {
			_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
			return 0, err
		}
		list = append(list, r)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(list) == 0 {
		return 0, nil
	}
	if s.blobs == nil {
		return 0, ErrFilesUnavailable
	}
	n := 0
	for _, r := range list {
		rc, err := s.blobs.Get(ctx, r.key)
		if err != nil {
			return n, err
		}
		data, err := io.ReadAll(io.LimitReader(rc, MaxAgentFileSize+1))
		_ = rc.Close()
		if err != nil {
			return n, err
		}
		id := newID()
		key := agentFilePrefix + toID + "/" + id
		if err := s.blobs.Put(ctx, key, bytes.NewReader(data), int64(len(data))); err != nil {
			return n, err
		}
		now := s.now()
		if _, err := s.db.W.ExecContext(ctx, `INSERT INTO agent_files(id, assistant_id, name, size, blob_key, content, created_by, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, id, toID, r.name, len(data), key, r.text, actor, now.UnixMilli()); err != nil {
			_ = s.blobs.Delete(ctx, key)
			return n, err
		}
		n++
	}
	return n, nil
}
