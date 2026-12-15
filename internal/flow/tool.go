package flow

import (
	"context"
	"database/sql"
	"encoding/json"
)

// ToolInfo describes a flow for use as an agent tool: its name and kind and,
// when it is published, the live version's input fields and output names.
type ToolInfo struct {
	Name        string
	Description string
	Kind        string
	Published   bool
	Inputs      []InputField
	Outputs     []string
	// HasHuman tells that the live version waits for a person somewhere: such
	// a flow cannot be a tool, the agent would wait for days.
	HasHuman bool
}

// ToolInfo reads what a flow offers as a tool. It is cheap enough to call
// every time an agent gets its tools, so a republished flow is seen at once.
// A flow that does not exist in the orbit gives identity.ErrNotFound.
func (s *Service) ToolInfo(ctx context.Context, orbitID, id string) (*ToolInfo, error) {
	var info ToolInfo
	var live sql.NullString
	err := s.db.R.QueryRowContext(ctx, `SELECT f.kind, f.name, f.description, v.graph_json
		FROM flows f LEFT JOIN flow_versions v ON v.id = f.live_version_id WHERE f.id = ? AND f.orbit_id = ?`, id, orbitID).
		Scan(&info.Kind, &info.Name, &info.Description, &live)
	if err != nil {
		return nil, notFound(err)
	}
	info.Inputs, info.Outputs = []InputField{}, []string{}
	if !live.Valid {
		return &info, nil
	}
	info.Published = true
	g, err := ParseGraph([]byte(live.String))
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, n := range g.Nodes {
		if n.Type == "human" {
			info.HasHuman = true
		}
		if n.Parent != "" {
			continue
		}
		switch n.Type {
		case "start":
			var st startNode
			if json.Unmarshal(n.Data, &st) == nil && st.Inputs != nil {
				info.Inputs = st.Inputs
			}
		case "end":
			var en endNode
			if json.Unmarshal(n.Data, &en) == nil {
				for _, o := range en.Outputs {
					if o.Name != "" && !seen[o.Name] {
						seen[o.Name] = true
						info.Outputs = append(info.Outputs, o.Name)
					}
				}
			}
		}
	}
	return &info, nil
}
