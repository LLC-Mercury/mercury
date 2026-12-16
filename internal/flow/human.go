package flow

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// The human step («Ждать человека») pauses a run until a person fills in a
// form or the time runs out. The engine never runs it: a ready human step
// becomes a wait (runState.waitFor), the run is saved and leaves memory, and
// an answer resumes it on the same run id (waits.go).

const (
	maxHumanSteps   = 10
	maxHumanFields  = 30
	defaultWaitHrs  = 72
	maxWaitHrs      = 720
	timeoutHandle   = "timeout"
	maxNotifyEmails = 20
)

// humanOutputs are the outputs every human step has besides its fields.
var humanOutputs = map[string]bool{"responded_by": true, "responded_at": true, "timed_out": true}

// HumanNotify says whom to tell that a person is needed. Values may hold
// references.
type HumanNotify struct {
	Email        string `json:"email"`
	TelegramChat string `json:"telegram_chat"`
}

type humanNode struct {
	Title        string       `json:"title"`
	Message      string       `json:"message"`
	Fields       []InputField `json:"fields"`
	SubmitLabel  string       `json:"submit_label"`
	TimeoutHours int          `json:"timeout_hours"`
	OnTimeout    string       `json:"on_timeout"` // fail | branch
	Notify       HumanNotify  `json:"notify"`
}

func (h *humanNode) timeout() time.Duration {
	hrs := h.TimeoutHours
	if hrs == 0 {
		hrs = defaultWaitHrs
	}
	return time.Duration(hrs) * time.Hour
}

func (h *humanNode) onTimeout() string {
	if h.OnTimeout == "" {
		return "fail"
	}
	return h.OnTimeout
}

func (h *humanNode) check(c *checker, n *cnode, cg *compiled) {
	if n.Parent != "" {
		c.err("human_in_loop", n.ID, "parent", "a step that waits for a person cannot be inside a loop")
	}
	if cg.kind == "chat" {
		c.err("human_in_chat", n.ID, "", "a chat flow cannot wait for a person; use a flow")
	}
	switch {
	case len(h.Fields) == 0:
		c.err("required", n.ID, "fields", "add at least one field for the person to fill in")
	case len(h.Fields) > maxHumanFields:
		c.err("too_many", n.ID, "fields", fmt.Sprintf("at most %d fields", maxHumanFields))
	}
	seen := map[string]bool{}
	for i, f := range h.Fields {
		field := fmt.Sprintf("fields.%d", i)
		switch {
		case !fieldNameRe.MatchString(f.Name):
			c.err("bad_name", n.ID, field, "a field name is letters, digits and _, starting with a letter")
		case humanOutputs[f.Name]:
			c.err("reserved_name", n.ID, field, f.Name+" is an output of the step itself; choose another name")
		case seen[f.Name]:
			c.err("duplicate_name", n.ID, field, "two fields have the same name")
		}
		seen[f.Name] = true
		switch f.Type {
		case "text", "paragraph", "number", "checkbox", "json":
		case "select":
			if len(f.Options) == 0 {
				c.err("required", n.ID, field+".options", "a choice field needs options")
			}
		default:
			c.err("bad_type", n.ID, field+".type", "unknown field type "+f.Type)
		}
	}
	if h.TimeoutHours != 0 && (h.TimeoutHours < 1 || h.TimeoutHours > maxWaitHrs) {
		c.err("bad_timeout", n.ID, "timeout_hours", fmt.Sprintf("the time to answer is 1 to %d hours", maxWaitHrs))
	}
	if h.OnTimeout != "" && h.OnTimeout != "fail" && h.OnTimeout != "branch" {
		c.err("bad_on_timeout", n.ID, "on_timeout", "on_timeout is fail or branch")
	}
	if utf8.RuneCountInString(h.Title) > 200 {
		c.err("too_long", n.ID, "title", "at most 200 characters")
	}
	if utf8.RuneCountInString(h.SubmitLabel) > 40 {
		c.err("too_long", n.ID, "submit_label", "at most 40 characters")
	}
	checkRefs(c, n, cg, "title", h.Title)
	checkRefs(c, n, cg, "message", h.Message)
	checkRefs(c, n, cg, "notify.email", h.Notify.Email)
	checkRefs(c, n, cg, "notify.telegram_chat", h.Notify.TelegramChat)
	if n.Retry != nil && n.Retry.Max > 0 || n.OnError != nil && n.OnError.Strategy != "" && n.OnError.Strategy != "fail" {
		c.warn("ignored_error_policy", n.ID, "on_error", "a step that waits for a person has no retries or error branch; use on_timeout")
	}
}

func (h *humanNode) outputs(*cnode) []Output {
	st := startNode{Inputs: h.Fields}
	out := st.outputs(nil)
	return append(out, Output{"responded_by", "string"}, Output{"responded_at", "string"}, Output{"timed_out", "boolean"})
}

func (h *humanNode) handles() []string {
	if h.OnTimeout == "branch" {
		return []string{"", timeoutHandle}
	}
	return plainHandle
}

// run is never called by the engine: drive turns a ready human step into a
// wait. It is here to satisfy spec.
func (h *humanNode) run(context.Context, *exec) (*result, error) {
	return nil, errors.New("a step that waits for a person cannot run on its own")
}

// cleanAnswer checks a person's values against the step's fields, the way a
// run's inputs are checked against the Start form.
func (h *humanNode) cleanAnswer(values map[string]any) (map[string]any, error) {
	st := startNode{Inputs: h.Fields}
	return st.cleanInputs(values)
}

// emptyAnswer is what a step that timed out gives: empty fields.
func emptyAnswer(fields []InputField) map[string]any {
	out := map[string]any{}
	for _, f := range fields {
		switch f.Type {
		case "checkbox":
			out[f.Name] = false
		case "number", "json":
			out[f.Name] = nil
		default:
			out[f.Name] = ""
		}
	}
	return out
}

var emailSplit = regexp.MustCompile(`[\s,;]+`)

// notifyEmails splits a rendered list of addresses; what does not look like
// an address is dropped.
func notifyEmails(s string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, e := range emailSplit.Split(s, -1) {
		e = strings.TrimSpace(e)
		at := strings.LastIndexByte(e, '@')
		if at <= 0 || at == len(e)-1 || len(e) > 254 || strings.ContainsAny(e, "<>\"()[]\\") {
			continue
		}
		k := strings.ToLower(e)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, e)
		if len(out) == maxNotifyEmails {
			break
		}
	}
	return out
}

// newWait is a wait that began in this part of the run; the service stores
// it when the run pauses.
type newWait struct {
	id, nodeID     string
	title, message string
	fields         []InputField
	submitLabel    string
	onTimeout      string
	timeout        time.Duration
	emails         []string
	telegram       string
	createdAt      time.Time
}

// waitFor turns a ready human step into a wait: it renders the texts with
// the values known now and tells the client the step waits. The wait's id is
// also the id of the step's trace entry.
func (r *runState) waitFor(n *cnode, sc *scope) string {
	h := n.spec.(*humanNode)
	r.steps.Add(1)
	w := &newWait{id: newID(), nodeID: n.ID, title: oneLine(r.red.text(sc.render(h.Title))), message: r.red.text(sc.render(h.Message)),
		fields: h.Fields, submitLabel: strings.TrimSpace(h.SubmitLabel), onTimeout: h.onTimeout(), timeout: h.timeout(),
		emails: notifyEmails(sc.render(h.Notify.Email)), telegram: strings.TrimSpace(sc.render(h.Notify.TelegramChat)),
		createdAt: r.clock()}
	if w.title == "" {
		w.title = oneLine(n.Title)
	}
	if w.fields == nil {
		w.fields = []InputField{}
	}
	r.mu.Lock()
	r.newWaits = append(r.newWaits, w)
	r.mu.Unlock()
	ev := &NodeEvent{ID: w.id, NodeID: n.ID, Type: n.Type, Title: n.Title, Status: "waiting", Attempt: 1,
		Inputs: waitInputs(w.title, w.message, w.fields), StartedAt: w.createdAt, Seq: r.seq.Add(1)}
	r.send(Event{Type: "node", Node: ev})
	return w.id
}

// oneLine collapses runs of spaces and line breaks: a wait's title is an
// email subject and a list entry.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// waitInputs are a human step's inputs in the trace: what the person saw.
func waitInputs(title, message string, fields []InputField) map[string]any {
	fs := make([]any, len(fields))
	for i, f := range fields {
		m := map[string]any{"name": f.Name, "label": f.Label, "type": f.Type, "required": f.Required}
		if len(f.Options) > 0 {
			opts := make([]any, len(f.Options))
			for j, o := range f.Options {
				opts[j] = o
			}
			m["options"] = opts
		}
		fs[i] = m
	}
	return clipMap(map[string]any{"title": title, "message": message, "fields": fs})
}

// answered is a wait that a person answered or that ran out of time, to be
// fed into a resumed run.
type answered struct {
	waitID    string
	nodeID    string
	expired   bool
	values    map[string]any // the checked answer; empty fields when expired
	by        string
	at        time.Time // when it was answered or expired
	createdAt time.Time
	inputs    map[string]any
}

// ErrWaitTimeout is the error of a run whose human step got no answer in time.
var ErrWaitTimeout = errors.New("nobody answered in time")

// inject finishes a human step with its answer: it publishes the outputs,
// records the step in the trace and decides its edges. An expired wait of a
// step that fails on timeout returns the run's error instead.
func (r *runState) inject(s *sched, sc *scope, a *answered) error {
	n := r.g.nodes[a.nodeID]
	if n == nil {
		return fmt.Errorf("the step %s is no longer in the flow", a.nodeID)
	}
	h, ok := n.spec.(*humanNode)
	if !ok {
		return fmt.Errorf("the step %s no longer waits for a person", a.nodeID)
	}
	if s.waits[n.ID] != a.waitID {
		return nil // not an open wait of this run: nothing to do
	}
	delete(s.waits, n.ID)
	ev := &NodeEvent{ID: a.waitID, NodeID: n.ID, Type: n.Type, Title: n.Title, Status: "succeeded", Attempt: 1,
		Inputs: a.inputs, StartedAt: a.createdAt, MS: a.at.Sub(a.createdAt).Milliseconds()}
	if ev.MS < 0 {
		ev.MS = 0
	}
	handle := ""
	out := map[string]any{}
	for k, v := range a.values {
		out[k] = v
	}
	if a.expired {
		if h.onTimeout() != "branch" {
			ev.Status, ev.Error, ev.Seq = "failed", ErrWaitTimeout.Error(), r.seq.Add(1)
			r.send(Event{Type: "node", Node: ev})
			return &NodeError{Node: n.ID, Title: n.Title, Code: "wait_timeout", Err: ErrWaitTimeout}
		}
		handle = timeoutHandle
		out["responded_by"], out["responded_at"], out["timed_out"] = "", "", true
	} else {
		out["responded_by"], out["responded_at"], out["timed_out"] = a.by, a.at.UTC().Format(time.RFC3339), false
	}
	sc.set(n.ID, out)
	ev.Outputs, ev.Handle, ev.Seq = clipMap(out), handle, r.seq.Add(1)
	r.send(Event{Type: "node", Node: ev})
	s.resolve(n, handle, false)
	return nil
}
