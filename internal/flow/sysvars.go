package flow

import (
	"strconv"
	"time"
)

// SysVar describes one read-only system variable, available as {{sys.NAME}}
// in every run.
type SysVar struct {
	Name string `json:"name"`
	Type string `json:"type"` // string | number
	// ChatOnly variables exist only in chat flows (elsewhere they are empty).
	ChatOnly    bool   `json:"chat_only,omitempty"`
	Description string `json:"description"`
}

// SystemVariables lists the system variables. user and now are older names
// kept for flows that already use them; user_id and timestamp are the
// documented ones.
func SystemVariables() []SysVar {
	return []SysVar{
		{Name: "run_id", Type: "string", Description: "The id of this run."},
		{Name: "flow_id", Type: "string", Description: "The id of the flow."},
		{Name: "app_version", Type: "string", Description: `The published version number the run uses, or "draft" for a test run of the draft.`},
		{Name: "user_id", Type: "string", Description: "Who is running: the end user's identifier from the access point (page visitor, API user, trigger, MCP) or the console account id; empty when unknown."},
		{Name: "source", Type: "string", Description: "Where the run came from: console, page, api, trigger, mcp or agent_tool."},
		{Name: "timestamp", Type: "number", Description: "When the run started, in Unix seconds."},
		{Name: "query", Type: "string", ChatOnly: true, Description: "The user's message in this turn."},
		{Name: "conversation_id", Type: "string", ChatOnly: true, Description: "The id of the conversation."},
		{Name: "dialogue_count", Type: "number", ChatOnly: true, Description: "The number of this turn in the conversation, counting from 1."},
		{Name: "user", Type: "string", Description: "Same as user_id (older name)."},
		{Name: "now", Type: "string", Description: "The start time as text (RFC 3339, UTC), older name of timestamp."},
	}
}

// sysSource names where a run came from for sys.source. The service records
// the caller's own word (web for a public page, agent for an agent's tool).
func sysSource(source string) string {
	switch source {
	case "web":
		return "page"
	case "agent":
		return "agent_tool"
	}
	return source
}

// sysInput is what the system variables are made of.
type sysInput struct {
	runID, flowID, source, user, query, convID string
	appVersion                                 string
	started                                    time.Time
	dialogue                                   int
}

func (i sysInput) values() map[string]any {
	return map[string]any{
		"run_id": i.runID, "flow_id": i.flowID, "app_version": i.appVersion,
		"user_id": i.user, "user": i.user, "source": sysSource(i.source),
		"timestamp": float64(i.started.Unix()), "now": i.started.UTC().Format(time.RFC3339),
		"query": i.query, "conversation_id": i.convID, "dialogue_count": float64(i.dialogue),
	}
}

func versionLabel(live *VersionInfo, useLive bool) string {
	if useLive && live != nil {
		return strconv.Itoa(live.Number)
	}
	return "draft"
}
