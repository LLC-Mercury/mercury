package studio

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"mercury/internal/identity"
	"mercury/internal/llm"
)

// Skills use the open SKILL.md format: a Markdown file that starts with YAML
// front matter holding a name and a description, followed by instructions.
// An agent always sees each attached skill's name and description; the body
// (and any extra text files) is read on demand with the load_skill tool, so a
// long skill costs nothing until it is needed (progressive disclosure).

const (
	maxSkillName      = 64
	maxSkillDesc      = 1024
	maxSkillBody      = 60000
	maxSkillFiles     = 20
	maxSkillFileSize  = 100 << 10
	maxSkillTotal     = 400 << 10
	maxSkillsPerOrbit = 200
	maxAgentSkills    = 20
	// MaxSkillUpload is the largest .md or .zip accepted.
	MaxSkillUpload = 2 << 20
	maxZipEntries  = 200
	skillFileName  = "SKILL.md"
)

var skillNameRe = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// SkillFile is an extra text file that ships with a skill (reference notes, templates).
type SkillFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// Skill is a stored skill.
type Skill struct {
	ID          string      `json:"id"`
	OrbitID     string      `json:"orbit_id"`
	Name        string      `json:"name"`
	Description string      `json:"description"`
	Body        string      `json:"body"`
	Files       []SkillFile `json:"files"`
	CreatedBy   string      `json:"created_by,omitempty"`
	CreatedAt   time.Time   `json:"created_at"`
	UpdatedAt   time.Time   `json:"updated_at"`
}

// SkillInput is what people write.
type SkillInput struct {
	Name        string      `json:"name"`
	Description string      `json:"description"`
	Body        string      `json:"body"`
	Files       []SkillFile `json:"files"`
}

// ParseSkillMD reads a SKILL.md document into its parts.
func ParseSkillMD(src string) (SkillInput, error) {
	src = strings.TrimPrefix(src, "\ufeff")
	src = strings.ReplaceAll(src, "\r\n", "\n")
	var in SkillInput
	rest, ok := strings.CutPrefix(src, "---\n")
	if !ok {
		return in, validation("skill", "no_front_matter", "SKILL.md must start with a --- front matter block holding name and description")
	}
	var front string
	if i := strings.Index(rest, "\n---"); i >= 0 {
		front = rest[:i]
		rest = rest[i+4:]
		// The closing line may carry nothing else.
		if j := strings.IndexByte(rest, '\n'); j >= 0 {
			if strings.TrimSpace(rest[:j]) != "" {
				return in, validation("skill", "bad_front_matter", "the closing --- must be on its own line")
			}
			rest = rest[j+1:]
		} else if strings.TrimSpace(rest) != "" {
			return in, validation("skill", "bad_front_matter", "the closing --- must be on its own line")
		} else {
			rest = ""
		}
	} else {
		return in, validation("skill", "bad_front_matter", "the front matter block is not closed with ---")
	}
	var meta struct {
		Name        string `yaml:"name"`
		Description string `yaml:"description"`
	}
	if err := yaml.Unmarshal([]byte(front), &meta); err != nil {
		return in, validation("skill", "bad_front_matter", "the front matter is not valid YAML")
	}
	in.Name = strings.TrimSpace(meta.Name)
	in.Description = strings.Join(strings.Fields(meta.Description), " ")
	in.Body = strings.TrimSpace(rest)
	return in, nil
}

// RenderSkillMD writes a skill back as a SKILL.md document.
func RenderSkillMD(s SkillInput) string {
	front, _ := yaml.Marshal(struct {
		Name        string `yaml:"name"`
		Description string `yaml:"description"`
	}{s.Name, s.Description})
	return "---\n" + string(front) + "---\n\n" + s.Body + "\n"
}

// cleanSkillPath checks a path inside a skill: relative, no "..", no
// backslashes or drive letters, not SKILL.md itself.
func cleanSkillPath(p string) (string, error) {
	bad := func(why string) error { return validation("files", "bad_path", "file path "+why) }
	if p == "" || len(p) > 200 {
		return "", bad("is empty or too long")
	}
	if strings.ContainsAny(p, "\\\x00:") || strings.HasPrefix(p, "/") {
		return "", bad("must be relative with forward slashes")
	}
	p = strings.TrimPrefix(p, "./")
	parts := strings.Split(p, "/")
	if len(parts) > 6 {
		return "", bad("is nested too deep")
	}
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." || strings.TrimSpace(seg) != seg {
			return "", bad("has an invalid part")
		}
	}
	p = path.Join(parts...)
	if strings.EqualFold(p, skillFileName) {
		return "", bad("cannot be SKILL.md (that is the skill itself)")
	}
	return p, nil
}

// isText reports whether data is readable text: valid UTF-8 without NULs.
func isText(b []byte) bool { return utf8.Valid(b) && bytes.IndexByte(b, 0) < 0 }

// validateSkill normalises and checks a skill.
func validateSkill(in *SkillInput) error {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		return validation("name", "required", "required")
	}
	if len(in.Name) > maxSkillName || !skillNameRe.MatchString(in.Name) {
		return validation("name", "invalid", "use lowercase letters, digits and hyphens, up to 64 characters (for example pdf-report)")
	}
	in.Description = strings.Join(strings.Fields(in.Description), " ")
	if in.Description == "" {
		return validation("description", "required", "required")
	}
	if utf8.RuneCountInString(in.Description) > maxSkillDesc {
		return validation("description", "too_long", fmt.Sprintf("at most %d characters", maxSkillDesc))
	}
	in.Body = strings.TrimSpace(strings.ToValidUTF8(in.Body, ""))
	if in.Body == "" {
		return validation("body", "required", "write the skill's instructions")
	}
	if len(in.Body) > maxSkillBody {
		return validation("body", "too_long", fmt.Sprintf("at most %d characters", maxSkillBody))
	}
	if len(in.Files) > maxSkillFiles {
		return validation("files", "too_many", fmt.Sprintf("at most %d extra files", maxSkillFiles))
	}
	seen := map[string]bool{}
	total := len(in.Body)
	files := make([]SkillFile, 0, len(in.Files))
	for _, f := range in.Files {
		p, err := cleanSkillPath(f.Path)
		if err != nil {
			return err
		}
		if seen[strings.ToLower(p)] {
			return validation("files", "duplicate", "two files have the same path")
		}
		seen[strings.ToLower(p)] = true
		if !isText([]byte(f.Content)) {
			return validation("files", "not_text", p+" is not a text file")
		}
		if len(f.Content) > maxSkillFileSize {
			return validation("files", "too_large", fmt.Sprintf("%s is over %d KB", p, maxSkillFileSize>>10))
		}
		total += len(f.Content)
		files = append(files, SkillFile{Path: p, Content: f.Content})
	}
	if total > maxSkillTotal {
		return validation("files", "too_large", fmt.Sprintf("a skill can hold up to %d KB in total", maxSkillTotal>>10))
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	in.Files = files
	return nil
}

// ParseSkillZip reads a skill folder packed as .zip: SKILL.md at the top or
// inside one top-level folder, with extra text files next to it. Binary files
// are skipped (and named in skipped); unsafe paths are an error.
func ParseSkillZip(data []byte) (in SkillInput, skipped []string, err error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return in, nil, validation("file", "bad_zip", "this is not a valid .zip file")
	}
	if len(zr.File) > maxZipEntries {
		return in, nil, validation("file", "too_many", fmt.Sprintf("the archive has more than %d entries", maxZipEntries))
	}
	// Find SKILL.md: the shallowest one, at the top or one folder down.
	prefix, found := "", false
	for _, f := range zr.File {
		name := strings.ReplaceAll(f.Name, "\\", "/")
		if f.FileInfo().IsDir() || path.Base(name) != skillFileName || strings.HasPrefix(name, "__MACOSX/") {
			continue
		}
		dir := path.Dir(name)
		if dir == "." {
			prefix, found = "", true
			break
		}
		if !strings.Contains(dir, "/") && !found {
			prefix, found = dir+"/", true
		}
	}
	if !found {
		return in, nil, validation("file", "no_skill_md", "the archive has no SKILL.md at its top level")
	}
	var budget int64 = MaxSkillUpload
	read := func(f *zip.File, limit int64) ([]byte, bool, error) {
		if f.UncompressedSize64 > math.MaxInt64 || int64(f.UncompressedSize64) > limit { //nolint:gosec // the first test rules out a wrap-around
			return nil, false, nil
		}
		rc, err := f.Open()
		if err != nil {
			return nil, false, validation("file", "bad_zip", "cannot read "+f.Name)
		}
		defer func() { _ = rc.Close() }()
		b, err := io.ReadAll(io.LimitReader(rc, limit+1))
		if err != nil {
			return nil, false, validation("file", "bad_zip", "cannot read "+f.Name)
		}
		if int64(len(b)) > limit {
			return nil, false, nil // the header lied about the size
		}
		budget -= int64(len(b))
		return b, true, nil
	}
	var skillDoc string
	for _, f := range zr.File {
		name := strings.ReplaceAll(f.Name, "\\", "/")
		if f.FileInfo().IsDir() || strings.HasPrefix(name, "__MACOSX/") || path.Base(name) == ".DS_Store" {
			continue
		}
		// Unsafe names are refused wherever they are, even outside the skill folder.
		for _, seg := range strings.Split(name, "/") {
			if seg == ".." {
				return in, nil, validation("file", "unsafe_path", "the archive has a path with ..")
			}
		}
		if strings.HasPrefix(name, "/") || strings.Contains(name, ":") || strings.Contains(name, "\x00") {
			return in, nil, validation("file", "unsafe_path", "the archive has an absolute path")
		}
		if !strings.HasPrefix(name, prefix) {
			skipped = append(skipped, name)
			continue
		}
		rel := strings.TrimPrefix(name, prefix)
		if rel == skillFileName {
			b, ok, err := read(f, maxSkillBody+maxSkillDesc+4096)
			if err != nil {
				return in, nil, err
			}
			if !ok {
				return in, nil, validation("body", "too_long", "SKILL.md is too large")
			}
			skillDoc = string(b)
			continue
		}
		if budget <= 0 {
			return in, nil, validation("file", "too_large", "the archive is too large when unpacked")
		}
		clean, perr := cleanSkillPath(rel)
		if perr != nil {
			skipped = append(skipped, name)
			continue
		}
		b, ok, err := read(f, maxSkillFileSize)
		if err != nil {
			return in, nil, err
		}
		if !ok || !isText(b) {
			skipped = append(skipped, name)
			continue
		}
		in.Files = append(in.Files, SkillFile{Path: clean, Content: string(b)})
	}
	doc, err := ParseSkillMD(skillDoc)
	if err != nil {
		return in, skipped, err
	}
	doc.Files = in.Files
	return doc, skipped, nil
}

// ---- storage ----

const skillColumns = `id, orbit_id, name, description, body, files_json, created_by, created_at, updated_at`

func scanSkill(r scanner) (*Skill, error) {
	var s Skill
	var files string
	var created, updated int64
	if err := r.Scan(&s.ID, &s.OrbitID, &s.Name, &s.Description, &s.Body, &files, &s.CreatedBy, &created, &updated); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(files), &s.Files); err != nil || s.Files == nil {
		s.Files = []SkillFile{}
	}
	s.CreatedAt, s.UpdatedAt = time.UnixMilli(created), time.UnixMilli(updated)
	return &s, nil
}

// ListSkills returns the orbit's skills by name.
func (s *Service) ListSkills(ctx context.Context, orbitID, actor string) ([]Skill, error) {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	rows, err := s.db.R.QueryContext(ctx, `SELECT `+skillColumns+` FROM agent_skills WHERE orbit_id = ? ORDER BY name LIMIT 500`, orbitID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Skill{}
	for rows.Next() {
		sk, err := scanSkill(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *sk)
	}
	return out, rows.Err()
}

// GetSkill returns one skill.
func (s *Service) GetSkill(ctx context.Context, orbitID, actor, id string) (*Skill, error) {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	return s.skill(ctx, orbitID, id)
}

func (s *Service) skill(ctx context.Context, orbitID, id string) (*Skill, error) {
	sk, err := scanSkill(s.db.R.QueryRowContext(ctx, `SELECT `+skillColumns+` FROM agent_skills WHERE id = ? AND orbit_id = ?`, id, orbitID))
	if err != nil {
		return nil, notFound(err)
	}
	return sk, nil
}

// CreateSkill stores a new skill.
func (s *Service) CreateSkill(ctx context.Context, orbitID, actor string, in SkillInput) (*Skill, error) {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	if err := validateSkill(&in); err != nil {
		return nil, err
	}
	var n int
	if err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM agent_skills WHERE orbit_id = ?`, orbitID).Scan(&n); err != nil {
		return nil, err
	}
	if n >= maxSkillsPerOrbit {
		return nil, validation("skills", "too_many", fmt.Sprintf("an orbit can hold up to %d skills", maxSkillsPerOrbit))
	}
	if err := s.skillNameFree(ctx, orbitID, "", in.Name); err != nil {
		return nil, err
	}
	files, _ := json.Marshal(in.Files)
	now := s.now()
	sk := &Skill{ID: newID(), OrbitID: orbitID, Name: in.Name, Description: in.Description, Body: in.Body, Files: in.Files,
		CreatedBy: actor, CreatedAt: now, UpdatedAt: now}
	_, err := s.db.W.ExecContext(ctx, `INSERT INTO agent_skills(`+skillColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sk.ID, orbitID, sk.Name, sk.Description, sk.Body, string(files), actor, now.UnixMilli(), now.UnixMilli())
	if err != nil {
		return nil, err
	}
	return sk, nil
}

func (s *Service) skillNameFree(ctx context.Context, orbitID, exceptID, name string) error {
	var id string
	err := s.db.R.QueryRowContext(ctx, `SELECT id FROM agent_skills WHERE orbit_id = ? AND name = ?`, orbitID, name).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && id == exceptID) {
		return nil
	}
	if err != nil {
		return err
	}
	return validation("name", "taken", "a skill with this name already exists")
}

// UpdateSkill replaces a skill's content.
func (s *Service) UpdateSkill(ctx context.Context, orbitID, actor, id string, in SkillInput) (*Skill, error) {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	if err := validateSkill(&in); err != nil {
		return nil, err
	}
	if err := s.skillNameFree(ctx, orbitID, id, in.Name); err != nil {
		return nil, err
	}
	files, _ := json.Marshal(in.Files)
	res, err := s.db.W.ExecContext(ctx, `UPDATE agent_skills SET name = ?, description = ?, body = ?, files_json = ?, updated_at = ? WHERE id = ? AND orbit_id = ?`,
		in.Name, in.Description, in.Body, string(files), s.now().UnixMilli(), id, orbitID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, identity.ErrNotFound
	}
	return s.skill(ctx, orbitID, id)
}

// DeleteSkill removes a skill and takes its id out of the agents that listed
// it (their drafts; a published version is a snapshot and stays as it was,
// where a missing skill is skipped when the agent runs).
func (s *Service) DeleteSkill(ctx context.Context, orbitID, actor, id string) error {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return err
	}
	return s.db.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM agent_skills WHERE id = ? AND orbit_id = ?`, id, orbitID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return identity.ErrNotFound
		}
		rows, err := tx.QueryContext(ctx, `SELECT id, config_json FROM assistants WHERE orbit_id = ? AND config_json LIKE ?`, orbitID, "%"+id+"%")
		if err != nil {
			return err
		}
		type draft struct{ id, config string }
		var drafts []draft
		for rows.Next() {
			var d draft
			if err := rows.Scan(&d.id, &d.config); err != nil {
				_ = rows.Close() //nolint:sqlclosecheck // closed eagerly: the connection is needed again below
				return err
			}
			drafts = append(drafts, d)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		_ = rows.Close()
		for _, d := range drafts {
			var cfg Config
			if json.Unmarshal([]byte(d.config), &cfg) != nil {
				continue
			}
			kept := slices.DeleteFunc(slices.Clone(cfg.Agent.Skills), func(x string) bool { return x == id })
			if len(kept) == len(cfg.Agent.Skills) {
				continue
			}
			cfg.Agent.Skills = kept
			body, _ := json.Marshal(cfg)
			if _, err := tx.ExecContext(ctx, `UPDATE assistants SET config_json = ? WHERE id = ?`, string(body), d.id); err != nil {
				return err
			}
		}
		return nil
	})
}

// ImportSkill reads an uploaded .md (a SKILL.md) or .zip (a skill folder) and
// stores it. Files that were left out are named in skipped.
func (s *Service) ImportSkill(ctx context.Context, orbitID, actor, filename string, data []byte) (*Skill, []string, error) {
	if _, err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, nil, err
	}
	if len(data) > MaxSkillUpload {
		return nil, nil, validation("file", "too_large", fmt.Sprintf("at most %d MB", MaxSkillUpload>>20))
	}
	var in SkillInput
	var skipped []string
	var err error
	switch strings.ToLower(path.Ext(filename)) {
	case ".md", ".markdown":
		if !isText(data) {
			return nil, nil, validation("file", "not_text", "this is not a text file")
		}
		in, err = ParseSkillMD(string(data))
	case ".zip":
		in, skipped, err = ParseSkillZip(data)
	default:
		return nil, nil, validation("file", "unsupported", "upload a SKILL.md or a .zip with a skill folder")
	}
	if err != nil {
		return nil, nil, err
	}
	sk, err := s.CreateSkill(ctx, orbitID, actor, in)
	return sk, skipped, err
}

// ---- at run time ----

// skillsFor loads the skills an agent lists, in the order listed. Ids that
// no longer exist are dropped.
func (s *Service) skillsFor(ctx context.Context, orbitID string, ids []string) ([]*Skill, error) {
	var out []*Skill
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		sk, err := s.skill(ctx, orbitID, id)
		if errors.Is(err, identity.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, sk)
	}
	return out, nil
}

// skillNote lists the skills in the system prompt: names and descriptions only.
func skillNote(skills []*Skill) string {
	if len(skills) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n---\nSkills. You have skills: ready-made instructions for particular kinds of tasks. " +
		"Only their names and descriptions are shown here. When a task matches a skill, call the load_skill tool " +
		"with its name to read the full instructions before you act, then follow them.\n")
	for _, sk := range skills {
		fmt.Fprintf(&b, "- %s: %s\n", sk.Name, sk.Description)
	}
	return strings.TrimRight(b.String(), "\n")
}

// loadSkillTool is the built-in tool that gives an agent a skill's body.
func loadSkillTool(skills []*Skill) AgentTool {
	byName := map[string]*Skill{}
	names := make([]string, 0, len(skills))
	for _, sk := range skills {
		byName[sk.Name] = sk
		names = append(names, sk.Name)
	}
	return AgentTool{
		Tool: llm.Tool{
			Name: "load_skill",
			Description: "Loads a skill's full instructions. Call it when a task matches a skill listed in the system prompt. " +
				"Pass file to read one of the extra files the instructions mention.",
			Parameters: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string","description":"the skill's name"},` +
				`"file":{"type":"string","description":"optional path of an extra file of the skill"}},"required":["name"]}`),
		},
		Title:  "Skills",
		Source: "Mercury",
		Run: func(_ context.Context, raw json.RawMessage) (string, bool, error) {
			var a struct{ Name, File string }
			_ = json.Unmarshal(raw, &a)
			sk := byName[strings.TrimSpace(a.Name)]
			if sk == nil {
				return fmt.Sprintf("there is no skill %q; available skills: %s", a.Name, strings.Join(names, ", ")), true, nil
			}
			if a.File != "" {
				for _, f := range sk.Files {
					if f.Path == strings.TrimPrefix(a.File, "./") {
						return f.Content, false, nil
					}
				}
				return fmt.Sprintf("the skill %q has no file %q", sk.Name, a.File), true, nil
			}
			out := sk.Body
			if len(sk.Files) > 0 {
				out += "\n\n---\nExtra files of this skill (read one with load_skill and its file argument):"
				for _, f := range sk.Files {
					out += "\n- " + f.Path
				}
			}
			return out, false, nil
		},
	}
}
