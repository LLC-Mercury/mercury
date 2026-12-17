package library

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"mercury/internal/identity"
)

// A data source connection is the account a Notion workspace, a Google Drive
// or a website is read through. Mercury keeps each library's source on its
// own row; the connection groups the sources of one account across the
// orbit: Notion by workspace, Google Drive by service account, a website by
// host. The console lists connections, reconnects them with a new token and
// disconnects them, on top of the per-library source code.

// ConnectionLibrary is a knowledge base that reads through a connection.
type ConnectionLibrary struct {
	LibraryID   string     `json:"library_id"`
	LibraryName string     `json:"library_name"`
	SourceID    string     `json:"source_id"`
	SourceName  string     `json:"source_name"`
	Status      string     `json:"status"`
	Error       string     `json:"error,omitempty"`
	Documents   int        `json:"documents"`
	LastSyncAt  *time.Time `json:"last_sync_at,omitempty"`
}

// DataConnection is one account (or website) and the knowledge bases that use it.
type DataConnection struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	// Name is what the source calls itself; Account is the workspace, the
	// service account or the host.
	Name    string `json:"name"`
	Account string `json:"account"`
	// HasToken is set when the connection holds a credential that can be replaced.
	HasToken  bool                `json:"has_token"`
	Status    string              `json:"status"`
	Error     string              `json:"error,omitempty"`
	Documents int                 `json:"documents"`
	LastSync  *time.Time          `json:"last_sync_at,omitempty"`
	Libraries []ConnectionLibrary `json:"libraries"`
}

// connectionKey names a source's account.
func connectionIdentity(src *Source) string {
	switch src.Kind {
	case "notion":
		var c NotionConfig
		_ = json.Unmarshal(src.Config, &c)
		if c.Workspace != "" {
			return c.Workspace
		}
	case "gdrive":
		var c GDriveConfig
		_ = json.Unmarshal(src.Config, &c)
		if c.ServiceAccount != "" {
			return c.ServiceAccount
		}
	case "web":
		var c struct {
			URL string `json:"url"`
		}
		_ = json.Unmarshal(src.Config, &c)
		if u, ok := canonicalURL(nil, c.URL); ok {
			return strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
		}
	}
	return src.ID // unknown account: the source stands alone
}

func connectionID(kind, account string) string {
	sum := sha256.Sum256([]byte(kind + "\x00" + account))
	return kind + "-" + hex.EncodeToString(sum[:8])
}

type sourceRow struct {
	src         *Source
	libraryName string
	documents   int
}

// connections loads every source of the orbit with its library and its document count.
func (s *Service) connections(ctx context.Context, orbitID string) ([]DataConnection, map[string][]sourceRow, error) {
	rows, err := s.db.R.QueryContext(ctx, `SELECT s.id, s.orbit_id, s.library_id, s.kind, s.name, s.config_json, s.secret_sealed, s.schedule, s.status,
		s.error, s.pages, s.result_json, s.last_sync_at, s.next_sync_at, s.created_by, s.created_at, s.updated_at, l.name,
		(SELECT COUNT(*) FROM documents d WHERE d.source_id = s.id)
		FROM library_sources s JOIN libraries l ON l.id = s.library_id WHERE s.orbit_id = ? ORDER BY s.created_at`, orbitID)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = rows.Close() }()
	groups := map[string][]sourceRow{}
	byID := map[string]*DataConnection{}
	var order []string
	for rows.Next() {
		var x sourceRow
		src, err := scanSourceWith(rows, &x.libraryName, &x.documents)
		if err != nil {
			return nil, nil, err
		}
		x.src = src
		account := connectionIdentity(src)
		id := connectionID(src.Kind, account)
		c := byID[id]
		if c == nil {
			c = &DataConnection{ID: id, Kind: src.Kind, Name: src.Name, Account: account, Status: "idle", Libraries: []ConnectionLibrary{}}
			if account == src.ID {
				c.Account = ""
			}
			byID[id] = c
			order = append(order, id)
		}
		groups[id] = append(groups[id], x)
		c.HasToken = c.HasToken || src.HasToken
		c.Documents += x.documents
		if src.LastSyncAt != nil && (c.LastSync == nil || src.LastSyncAt.After(*c.LastSync)) {
			c.LastSync = src.LastSyncAt
		}
		switch {
		case src.Status == "error" && c.Status != "syncing":
			c.Status, c.Error = "error", src.Error
		case src.Status == "syncing":
			c.Status = "syncing"
		}
		c.Libraries = append(c.Libraries, ConnectionLibrary{LibraryID: src.LibraryID, LibraryName: x.libraryName, SourceID: src.ID,
			SourceName: src.Name, Status: src.Status, Error: src.Error, Documents: x.documents, LastSyncAt: src.LastSyncAt})
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	out := make([]DataConnection, 0, len(order))
	for _, id := range order {
		out = append(out, *byID[id])
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Kind < out[j].Kind })
	return out, groups, nil
}

// ListConnections returns the orbit's data source connections. Viewers may read them.
func (s *Service) ListConnections(ctx context.Context, orbitID, actor string) ([]DataConnection, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	list, _, err := s.connections(ctx, orbitID)
	return list, err
}

func (s *Service) connection(ctx context.Context, orbitID, id string) (*DataConnection, []sourceRow, error) {
	list, groups, err := s.connections(ctx, orbitID)
	if err != nil {
		return nil, nil, err
	}
	for i := range list {
		if list[i].ID == id {
			return &list[i], groups[id], nil
		}
	}
	return nil, nil, identity.ErrNotFound
}

// ConnectSource adds a source to a library from the data sources page.
// Admins and above may.
func (s *Service) ConnectSource(ctx context.Context, orbitID, actor string, libraryID string, in SourceInput) (*Source, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
		return nil, err
	}
	return s.CreateSource(ctx, orbitID, libraryID, actor, in)
}

// ReconnectConnection replaces the credential of every source of a
// connection (a new Notion token, a new service-account key) and syncs them
// again. Websites have no credential. Admins and above may.
func (s *Service) ReconnectConnection(ctx context.Context, orbitID, id, actor, token string) (*DataConnection, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
		return nil, err
	}
	c, rows, err := s.connection(ctx, orbitID, id)
	if err != nil {
		return nil, err
	}
	if c.Kind == "web" {
		return nil, validation("kind", "no_credential", "a website has no credential to replace")
	}
	if strings.TrimSpace(token) == "" {
		return nil, validation("token", "required", "paste the new token")
	}
	for _, r := range rows {
		if _, err := s.UpdateSource(ctx, orbitID, r.src.LibraryID, r.src.ID, actor, SourceInput{Token: &token}); err != nil {
			return nil, err
		}
		// A busy source is already syncing with the old token's run; the
		// next scheduled or manual sync uses the new one.
		if _, err := s.startSync(ctx, r.src.ID); err != nil {
			s.opt.Log.Warn("sync after reconnect", "source", r.src.ID, "err", err)
		}
	}
	// The workspace or account may be a different one now, which changes the connection's id.
	list, _, err := s.connections(ctx, orbitID)
	if err != nil {
		return nil, err
	}
	for i := range list {
		for _, l := range list[i].Libraries {
			if l.SourceID == rows[0].src.ID {
				return &list[i], nil
			}
		}
	}
	return nil, identity.ErrNotFound
}

// InUseError says a connection cannot be removed without losing documents.
type InUseError struct {
	Libraries []ConnectionLibrary
	Documents int
}

func (e *InUseError) Error() string {
	return "in_use: documents of this connection are used by knowledge bases"
}

// DisconnectConnection removes every source of a connection. A connection
// whose sources have documents is in use: it is refused with an *InUseError
// unless force is set, which deletes those documents with their sources.
// It returns how many documents went. Admins and above may.
func (s *Service) DisconnectConnection(ctx context.Context, orbitID, id, actor string, force bool) (int, *DataConnection, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleAdmin); err != nil {
		return 0, nil, err
	}
	c, rows, err := s.connection(ctx, orbitID, id)
	if err != nil {
		return 0, nil, err
	}
	if c.Documents > 0 && !force {
		return 0, c, &InUseError{Libraries: c.Libraries, Documents: c.Documents}
	}
	removed := 0
	for _, r := range rows {
		n, err := s.DeleteSource(ctx, orbitID, r.src.LibraryID, r.src.ID, actor)
		if err != nil {
			return removed, c, err
		}
		removed += n
	}
	return removed, c, nil
}
