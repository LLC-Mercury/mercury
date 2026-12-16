package flow

import (
	"context"
	"sort"
	"strings"
	"time"

	"mercury/internal/moderation"
)

// Content moderation of flows (package moderation holds the settings and the
// checkers; the app id is the flow's id).
//
//   - The question is checked before the graph starts: a chat flow's query,
//     or for a flow the text of its string inputs. A flagged one ends the run
//     at once with the preset reply; the run is recorded as moderated.
//   - The answer is checked once, whole, when the run ends: while output
//     moderation is on, "answer" events are held back (nothing unchecked is
//     streamed), then the answer is released in one piece, or replaced by the
//     preset reply. A flow without an answer has its string outputs checked
//     and, when flagged, every output is replaced by the preset reply.
//   - Node traces are not moderated: they are for the people who build the flow.

func labelled(point string, v moderation.Verdict) string {
	if n := v.Note(); n != "" {
		return point + ": " + n
	}
	return ""
}

// moderationInput is the text of a question to check.
func moderationInput(kind, query string, inputs map[string]any) string {
	var parts []string
	if query != "" {
		parts = append(parts, query)
	}
	keys := make([]string, 0, len(inputs))
	for k := range inputs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if s, ok := inputs[k].(string); ok && strings.TrimSpace(s) != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "\n")
}

// moderationOutput is the text of an answer to check: the answer, then the
// string values of the outputs.
func moderationOutput(res *RunResult) string {
	parts := []string{}
	if res.Answer != "" {
		parts = append(parts, res.Answer)
	}
	keys := make([]string, 0, len(res.Outputs))
	for k := range res.Outputs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		parts = append(parts, jsonStrings(res.Outputs[k])...)
	}
	return strings.Join(parts, "\n")
}

// jsonStrings collects the strings inside a JSON value.
func jsonStrings(v any) []string {
	switch x := v.(type) {
	case string:
		if strings.TrimSpace(x) != "" {
			return []string{x}
		}
	case []any:
		var out []string
		for _, e := range x {
			out = append(out, jsonStrings(e)...)
		}
		return out
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var out []string
		for _, k := range keys {
			out = append(out, jsonStrings(x[k])...)
		}
		return out
	}
	return nil
}

// replaceOutputs puts the reply in place of every output, keeping the names.
func replaceOutputs(outs map[string]any, reply string) map[string]any {
	if len(outs) == 0 {
		return map[string]any{}
	}
	out := make(map[string]any, len(outs))
	for k := range outs {
		out[k] = reply
	}
	return out
}

// endOutputNames lists the outputs the graph's End nodes declare.
func endOutputNames(cg *compiled) []string {
	var names []string
	seen := map[string]bool{}
	for _, n := range cg.order {
		if e, ok := n.spec.(*endNode); ok && n.Parent == "" {
			for _, o := range e.Outputs {
				if o.Name != "" && !seen[o.Name] {
					seen[o.Name] = true
					names = append(names, o.Name)
				}
			}
		}
	}
	return names
}

// markModeration records on the run what moderation did: moderated is "",
// "input" or "output"; note is the reason or the checker's error.
func (s *Service) markModeration(runID, moderated, note string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := s.db.W.ExecContext(ctx, `UPDATE flow_runs SET moderated = ?, moderation_note = ? WHERE id = ?`, moderated, note, runID); err != nil {
		s.log.Warn("flows: recording moderation", "run", runID, "err", err)
	}
}

// moderatedInput ends a run whose question was flagged: the preset reply is
// the answer, and the graph never ran.
func (s *Service) moderatedInput(m *runMeta, rs *runState, v moderation.Verdict, onEvent func(Event)) *RunResult {
	res := &RunResult{RunID: m.runID, ConversationID: m.convID, Status: "succeeded", Answer: v.Reply, Outputs: map[string]any{}}
	if m.kind != "chat" {
		for _, name := range endOutputNames(rs.g) {
			res.Outputs[name] = v.Reply
		}
		if len(res.Outputs) == 0 {
			res.Outputs["reply"] = v.Reply
		}
	}
	if onEvent != nil {
		onEvent(Event{Type: "answer", Answer: v.Reply})
	}
	s.finish(m.runID, res)
	s.markModeration(m.runID, moderation.PointInput, v.Note())
	return res
}

// moderateOutput checks the answer of a finished part and releases the answer
// events that were held back: the answer itself or the preset reply.
func (s *Service) moderateOutput(ctx context.Context, m *runMeta, rs *runState, res *RunResult) {
	note := m.modNote
	moderated := ""
	if text := moderationOutput(res); text != "" {
		v := s.guard.Check(context.WithoutCancel(ctx), m.orbitID, m.flowID, moderation.PointOutput, text)
		if v.Flagged {
			moderated = moderation.PointOutput
			res.Answer, res.Outputs = v.Reply, replaceOutputs(res.Outputs, v.Reply)
		}
		if n := labelled(moderation.PointOutput, v); n != "" {
			if note != "" {
				note += "; "
			}
			note += n
		}
	}
	if res.Answer != "" {
		rs.send(Event{Type: "answer", Answer: res.Answer})
	}
	if moderated != "" || note != "" {
		s.markModeration(m.runID, moderated, note)
	}
}
