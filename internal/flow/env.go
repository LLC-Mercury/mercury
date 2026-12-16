package flow

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Environment variables belong to a flow's graph: they are saved with the
// draft, copied into every published version, and restored with it. They are
// read in any text field as {{env.NAME}}. A secret is stored encrypted with
// the orbit's data key and never leaves the server in clear: the console
// reads it masked (HasValue) and replaces it by sending a new Value; export,
// templates and publications carry the variable with an empty value.
//
// The environment is not part of what the graph editors share live; it is
// changed with Service.SetEnv, and a plain graph save leaves it alone.

// Environment variable types.
const (
	EnvString = "string"
	EnvNumber = "number"
	EnvSecret = "secret"
)

// Limits of the environment.
const (
	MaxEnvVars     = 50
	maxEnvValueLen = 4096
	maxSecretLen   = 8192
)

var envNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// EnvVar is one environment variable.
type EnvVar struct {
	// ID is stable across renames; the server assigns it.
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
	// Value is the text of a string or number. For a secret it is write-only:
	// it is set when someone types a new value and is never returned.
	Value string `json:"value"`
	// HasValue tells, for a secret read by the console, that one is stored.
	HasValue bool `json:"has_value,omitempty"`
	// Enc is the stored ciphertext of a secret (internal; cleared before the
	// graph leaves the service).
	Enc string `json:"enc,omitempty"`
}

// ErrNoKeys is returned when secrets are used on a server built without a keyring.
var ErrNoKeys = errors.New("secret variables need the server's encryption key")

func newEnvID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func envAD(flowID, id string) []byte { return []byte("flow_env:" + flowID + ":" + id) }

// cloneEnv copies a graph's environment so callers may change it.
func cloneEnv(in []EnvVar) []EnvVar {
	out := make([]EnvVar, len(in))
	copy(out, in)
	return out
}

// validateEnv checks names, types, values and the count.
func validateEnv(list []EnvVar) error {
	if len(list) > MaxEnvVars {
		return validation("env", "too_many", fmt.Sprintf("at most %d environment variables", MaxEnvVars))
	}
	seen := map[string]bool{}
	for i, v := range list {
		field := fmt.Sprintf("env.%d", i)
		if !envNameRe.MatchString(v.Name) {
			return validation(field+".name", "invalid", "a name is letters, digits and _, not starting with a digit, up to 64 characters")
		}
		if seen[v.Name] {
			return validation(field+".name", "duplicate", "two variables have the name "+v.Name)
		}
		seen[v.Name] = true
		switch v.Type {
		case EnvString:
			if utf8.RuneCountInString(v.Value) > maxEnvValueLen {
				return validation(field+".value", "too_long", fmt.Sprintf("at most %d characters", maxEnvValueLen))
			}
		case EnvNumber:
			f, err := strconv.ParseFloat(strings.TrimSpace(v.Value), 64)
			if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
				return validation(field+".value", "invalid", "a number variable needs a number")
			}
		case EnvSecret:
			if utf8.RuneCountInString(v.Value) > maxSecretLen {
				return validation(field+".value", "too_long", fmt.Sprintf("at most %d characters", maxSecretLen))
			}
		default:
			return validation(field+".type", "invalid", "type is string, number or secret")
		}
	}
	return nil
}

// sealEnv turns what a client sent into what is stored: new secret values are
// encrypted, secrets sent without a value keep the stored ciphertext (matched
// by id, then by name), and every variable gets an id.
func (s *Service) sealEnv(ctx context.Context, orbitID, flowID string, in, prev []EnvVar) ([]EnvVar, error) {
	if err := validateEnv(in); err != nil {
		return nil, err
	}
	byID, byName := map[string]EnvVar{}, map[string]EnvVar{}
	for _, p := range prev {
		byID[p.ID], byName[p.Name] = p, p
	}
	used := map[string]bool{}
	out := make([]EnvVar, 0, len(in))
	for _, v := range in {
		if v.ID == "" || used[v.ID] {
			v.ID = newEnvID()
			if p, ok := byName[v.Name]; ok && !used[p.ID] {
				v.ID = p.ID
			}
		}
		used[v.ID] = true
		v.HasValue, v.Enc = false, ""
		switch v.Type {
		case EnvString:
			v.Value = strings.TrimSpace(v.Value)
		case EnvNumber:
			v.Value = strings.TrimSpace(v.Value)
		case EnvSecret:
			if v.Value != "" {
				if s.keys == nil {
					return nil, ErrNoKeys
				}
				dek, err := s.wrappedDEK(ctx, orbitID)
				if err != nil {
					return nil, err
				}
				enc, err := s.keys.Encrypt(dek, []byte(v.Value), envAD(flowID, v.ID))
				if err != nil {
					return nil, err
				}
				v.Enc = base64.StdEncoding.EncodeToString(enc)
			} else if p, ok := byID[v.ID]; ok && p.Type == EnvSecret {
				v.Enc = p.Enc
			}
			v.Value = ""
		}
		out = append(out, v)
	}
	return out, nil
}

func (s *Service) wrappedDEK(ctx context.Context, orbitID string) ([]byte, error) {
	var dek []byte
	if err := s.db.R.QueryRowContext(ctx, `SELECT wrapped_dek FROM secrets_keys WHERE orbit_id = ?`, orbitID).Scan(&dek); err != nil {
		return nil, fmt.Errorf("orbit data key: %w", err)
	}
	return dek, nil
}

// openEnv builds what {{env.NAME}} reads: strings, numbers, and decrypted
// secrets. It also returns the secrets' values, for redaction.
func (s *Service) openEnv(ctx context.Context, orbitID, flowID string, list []EnvVar) (map[string]any, []string, error) {
	env := map[string]any{}
	var secretVals []string
	var dek []byte
	for _, v := range list {
		switch v.Type {
		case EnvString:
			env[v.Name] = v.Value
		case EnvNumber:
			f, _ := strconv.ParseFloat(strings.TrimSpace(v.Value), 64)
			env[v.Name] = f
		case EnvSecret:
			if v.Enc == "" {
				env[v.Name] = ""
				continue
			}
			if s.keys == nil {
				return nil, nil, ErrNoKeys
			}
			if dek == nil {
				var err error
				if dek, err = s.wrappedDEK(ctx, orbitID); err != nil {
					return nil, nil, err
				}
			}
			raw, err := base64.StdEncoding.DecodeString(v.Enc)
			if err != nil {
				return nil, nil, fmt.Errorf("the secret %s cannot be read", v.Name)
			}
			plain, err := s.keys.Decrypt(dek, raw, envAD(flowID, v.ID))
			if err != nil {
				return nil, nil, fmt.Errorf("the secret %s cannot be read", v.Name)
			}
			env[v.Name] = string(plain)
			secretVals = append(secretVals, string(plain))
		}
	}
	return env, secretVals, nil
}

// maskedEnv is the environment as the console may see it: no ciphertext, no
// secret value, only whether one is stored.
func maskedEnv(list []EnvVar) []EnvVar {
	out := make([]EnvVar, len(list))
	for i, v := range list {
		if v.Type == EnvSecret {
			v.HasValue, v.Value = v.Enc != "", ""
		}
		v.Enc = ""
		out[i] = v
	}
	return out
}

// exportedEnv is the environment as a file carries it: secrets keep their
// name and type with an empty value.
func exportedEnv(list []EnvVar) []EnvVar {
	out := make([]EnvVar, len(list))
	for i, v := range list {
		if v.Type == EnvSecret {
			v.Value = ""
		}
		v.Enc, v.HasValue = "", false
		out[i] = v
	}
	return out
}

// Masked returns a copy of the graph that is safe to send to a browser.
func (g *Graph) Masked() *Graph {
	if g == nil {
		return nil
	}
	c := *g
	c.Env = maskedEnv(g.Env)
	return &c
}

// ForExport returns a copy of the graph for a file, a template, a snippet or a
// marketplace publication: secrets are emptied and ciphertext is dropped. It
// never carries what a browser could not read.
func (g *Graph) ForExport() *Graph {
	if g == nil {
		return nil
	}
	c := *g
	c.Env = exportedEnv(g.Env)
	return &c
}

// ---- redaction ----

// redactMark replaces a secret in logs and traces.
const redactMark = "[secret]"

// redactor hides secret values in anything a run records or streams.
type redactor struct {
	vals []string // longest first, so one secret inside another is hidden whole
	pend string   // streamed text held back until it cannot start a secret
}

func newRedactor(vals []string) *redactor {
	var keep []string
	seen := map[string]bool{}
	add := func(v string) {
		if v != "" && !seen[v] {
			seen[v] = true
			keep = append(keep, v)
		}
	}
	for _, v := range vals {
		add(v)
	}
	// Then the encoded forms of each secret that is long enough to have them.
	for _, v := range vals {
		if len(v) >= minFormLen {
			for _, f := range secretForms(v) {
				add(f)
			}
		}
	}
	if len(keep) == 0 {
		return nil
	}
	sort.Slice(keep, func(i, j int) bool { return len(keep[i]) > len(keep[j]) })
	return &redactor{vals: keep}
}

// text hides every secret in s.
func (d *redactor) text(s string) string {
	if d == nil || s == "" {
		return s
	}
	for _, v := range d.vals {
		if strings.Contains(s, v) {
			s = strings.ReplaceAll(s, v, redactMark)
		}
	}
	return s
}

// value returns a copy of v with secrets hidden in every string, key included.
func (d *redactor) value(v any) any {
	if d == nil {
		return v
	}
	switch x := v.(type) {
	case string:
		return d.text(x)
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[d.text(k)] = d.value(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = d.value(e)
		}
		return out
	case []string:
		out := make([]string, len(x))
		for i, e := range x {
			out[i] = d.text(e)
		}
		return out
	}
	return v
}

func (d *redactor) mapValue(m map[string]any) map[string]any {
	if d == nil || m == nil {
		return m
	}
	return d.value(m).(map[string]any)
}

// feed takes a streamed chunk and returns the part that is safe to show: text
// that might be the start of a secret waits for the next chunk.
func (d *redactor) feed(chunk string) string {
	d.pend += chunk
	hold := 0
	for _, v := range d.vals {
		// the longest suffix of pend that is a proper prefix of v
		for n := min(len(v)-1, len(d.pend)); n > hold; n-- {
			if strings.HasSuffix(d.pend, v[:n]) {
				hold = n
				break
			}
		}
	}
	cut := len(d.pend) - hold
	// A whole secret may end inside the held tail (when another secret starts
	// there): move the cut past it so it is hidden in one piece.
	for moved := true; moved; {
		moved = false
		for _, v := range d.vals {
			for from := max(0, cut-len(v)+1); from < cut; {
				i := strings.Index(d.pend[from:], v)
				if i < 0 || from+i >= cut {
					break
				}
				if end := from + i + len(v); end > cut {
					cut, moved = end, true
				}
				from += i + 1
			}
		}
	}
	// do not cut a multi-byte character
	for cut > 0 && cut < len(d.pend) && !utf8.RuneStart(d.pend[cut]) {
		cut--
	}
	out := d.text(d.pend[:cut])
	d.pend = d.pend[cut:]
	return out
}

// flush returns what feed held back.
func (d *redactor) flush() string {
	out := d.text(d.pend)
	d.pend = ""
	return out
}

// event returns a copy of a node event with secrets hidden. The full output
// of a big step is hidden where it is made (runNode), before it is encoded.
func (d *redactor) event(e *NodeEvent) *NodeEvent {
	if d == nil || e == nil {
		return e
	}
	c := copyEvent(e)
	c.Inputs, c.Outputs = d.mapValue(e.Inputs), d.mapValue(e.Outputs)
	c.Logs, c.Error = d.text(e.Logs), d.text(e.Error)
	return c
}

// ---- saved state of a paused run ----

// A paused run keeps what its steps produced. When the flow has secrets, that
// may include values built from them (an Authorization header), so the saved
// state is encrypted with the orbit's data key; a state without secrets is
// kept as plain JSON, as before.
const sealedState = "enc1:"

func stateAD(runID string) []byte { return []byte("flow_run_state:" + runID) }

func (s *Service) sealState(ctx context.Context, orbitID, runID string, state []byte) (string, error) {
	if s.keys == nil {
		return "", ErrNoKeys
	}
	dek, err := s.wrappedDEK(ctx, orbitID)
	if err != nil {
		return "", err
	}
	enc, err := s.keys.Encrypt(dek, state, stateAD(runID))
	if err != nil {
		return "", err
	}
	return sealedState + base64.StdEncoding.EncodeToString(enc), nil
}

func (s *Service) openState(ctx context.Context, orbitID, runID, state string) (string, error) {
	rest, ok := strings.CutPrefix(state, sealedState)
	if !ok {
		return state, nil
	}
	if s.keys == nil {
		return "", ErrNoKeys
	}
	raw, err := base64.StdEncoding.DecodeString(rest)
	if err != nil {
		return "", err
	}
	dek, err := s.wrappedDEK(ctx, orbitID)
	if err != nil {
		return "", err
	}
	plain, err := s.keys.Decrypt(dek, raw, stateAD(runID))
	return string(plain), err
}
