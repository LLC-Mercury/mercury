package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"mercury/internal/identity"
	"mercury/internal/library/meta"
)

// Step types of a knowledge pipeline, in the order they run.
const (
	StepExtract  = "extract"
	StepClean    = "clean"
	StepSplit    = "split"
	StepLLM      = "llm"
	StepMetadata = "metadata"
	StepEmbed    = "embed"
)

// Split modes of the split step.
const (
	SplitGeneral     = "general"
	SplitParentChild = "parent_child"
)

// Tasks of the model step.
const (
	TaskSummary = "summary"
	TaskQA      = "qa"
)

// Limits on a pipeline.
const (
	maxCleanRules   = 20
	maxRuleLen      = 200
	maxMetaPairs    = 20
	maxPipelineJSON = 64 << 10
)

// Pipeline is the ordered list of steps that turns an uploaded file into
// indexed passages. Version 0 is the default pipeline (nothing saved yet):
// it is derived from the library's chunk settings and does what indexing
// did before pipelines existed.
type Pipeline struct {
	Version   int            `json:"version"`
	Default   bool           `json:"default"`
	Steps     []PipelineStep `json:"steps"`
	CreatedAt *time.Time     `json:"created_at,omitempty"`
	// Outdated counts documents last processed with another version.
	Outdated int `json:"outdated"`
}

// PipelineStep is one step; the field named like its type holds its settings.
type PipelineStep struct {
	Type    string      `json:"type"`
	Enabled bool        `json:"enabled"`
	Clean   *CleanStep  `json:"clean,omitempty"`
	Split   *SplitStep  `json:"split,omitempty"`
	LLM     *LLMStep    `json:"llm,omitempty"`
	Meta    []MetaPair  `json:"metadata,omitempty"`
	Info    *StepNotice `json:"info,omitempty"`
}

// StepNotice carries read-only facts the console shows on a step (the
// embedding model of the embed step).
type StepNotice struct {
	Model string `json:"model,omitempty"`
}

// CleanStep says what to take out of the extracted text.
type CleanStep struct {
	StripWhitespace bool          `json:"strip_whitespace"`
	StripURLs       bool          `json:"strip_urls"`
	StripEmails     bool          `json:"strip_emails"`
	Rules           []ReplaceRule `json:"rules"`
}

// ReplaceRule replaces what a regular expression (Go syntax) matches.
type ReplaceRule struct {
	Pattern string `json:"pattern"`
	Replace string `json:"replace"`
}

// SplitStep cuts the text into passages.
type SplitStep struct {
	// Mode is general or parent_child.
	Mode      string         `json:"mode"`
	MaxTokens int            `json:"max_tokens"`
	Overlap   int            `json:"overlap"`
	Separator string         `json:"separator"`
	Parent    ParentSettings `json:"parent"`
}

// LLMStep has a chat model of the orbit work on each passage: summarize it
// into metadata, or write question-answer pairs.
type LLMStep struct {
	Task         string `json:"task"`
	CredentialID string `json:"credential_id"`
	Model        string `json:"model"`
	// Language is auto (the passage's own), ru or en.
	Language string `json:"language"`
	// PerChunk is how many pairs per passage (qa only), 1..10.
	PerChunk int `json:"per_chunk"`
}

// MetaPair is a static key and value added to the metadata of every passage.
type MetaPair struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// DefaultSteps is the default pipeline for chunk settings: every step, the
// optional ones off unless the settings need them.
func DefaultSteps(c ChunkSettings) []PipelineStep {
	c = c.normalized()
	split := &SplitStep{Mode: SplitGeneral, MaxTokens: c.MaxTokens, Overlap: c.Overlap, Separator: c.Separator,
		Parent: ParentSettings{By: DefaultParent.By, MaxTokens: DefaultParent.MaxTokens}}
	if c.Mode == ModeParentChild {
		split.Mode = SplitParentChild
		split.Parent = c.Parent
	}
	llmStep := &LLMStep{Task: TaskSummary, Language: "auto", PerChunk: 5}
	llmOn := false
	if c.Mode == ModeQA {
		llmOn = true
		llmStep = &LLMStep{Task: TaskQA, CredentialID: c.QA.CredentialID, Model: c.QA.Model, Language: c.QA.Language, PerChunk: c.QA.PerChunk}
	}
	return []PipelineStep{
		{Type: StepExtract, Enabled: true},
		{Type: StepClean, Enabled: true, Clean: &CleanStep{StripWhitespace: true, StripURLs: c.RemoveLinks, StripEmails: c.RemoveLinks, Rules: []ReplaceRule{}}},
		{Type: StepSplit, Enabled: true, Split: split},
		{Type: StepLLM, Enabled: llmOn, LLM: llmStep},
		{Type: StepMetadata, Enabled: false, Meta: []MetaPair{}},
		{Type: StepEmbed, Enabled: true},
	}
}

func (p *Pipeline) step(typ string) *PipelineStep {
	for i := range p.Steps {
		if p.Steps[i].Type == typ {
			return &p.Steps[i]
		}
	}
	return nil
}

// settings are the chunk settings the pipeline amounts to: what the cutting
// code runs with, and what the library settings page shows.
func (p *Pipeline) settings() ChunkSettings {
	c := ChunkSettings{Mode: ModePlain, MaxTokens: DefaultChunks.MaxTokens, Overlap: DefaultChunks.Overlap}
	if st := p.step(StepClean); st != nil && st.Enabled && st.Clean != nil {
		c.RemoveLinks = st.Clean.StripURLs || st.Clean.StripEmails
	}
	if st := p.step(StepSplit); st != nil && st.Split != nil {
		c.MaxTokens, c.Overlap, c.Separator = st.Split.MaxTokens, st.Split.Overlap, st.Split.Separator
		if st.Split.Mode == SplitParentChild {
			c.Mode, c.Parent = ModeParentChild, st.Split.Parent
		}
	}
	if st := p.step(StepLLM); st != nil && st.Enabled && st.LLM != nil && st.LLM.Task == TaskQA && c.Mode == ModePlain {
		c.Mode = ModeQA
		c.QA = QASettings{CredentialID: st.LLM.CredentialID, Model: st.LLM.Model, Language: st.LLM.Language, PerChunk: st.LLM.PerChunk}
	}
	return c.normalized()
}

// withChunks returns the pipeline with its clean, split and question steps
// set to chunk settings (the library settings page changed them).
func (p Pipeline) withChunks(c ChunkSettings) Pipeline {
	c = c.normalized()
	def := DefaultSteps(c)
	steps := make([]PipelineStep, len(p.Steps))
	copy(steps, p.Steps)
	for i := range steps {
		switch steps[i].Type {
		case StepClean:
			if steps[i].Clean != nil {
				cl := *steps[i].Clean
				cl.StripURLs, cl.StripEmails = c.RemoveLinks, c.RemoveLinks
				steps[i].Clean = &cl
			}
		case StepSplit:
			steps[i].Split = def[2].Split
		case StepLLM:
			if c.Mode == ModeQA {
				steps[i].Enabled, steps[i].LLM = true, def[3].LLM
			} else if steps[i].LLM != nil && steps[i].LLM.Task == TaskQA {
				steps[i].Enabled = false
			}
		}
	}
	p.Steps = steps
	return p
}

// --- storage ---

// currentPipeline is the pipeline in force for a library: its highest saved
// version, or the default one.
func (s *Service) currentPipeline(ctx context.Context, lib *Library) (*Pipeline, error) {
	var version int
	var raw string
	var created int64
	err := s.db.R.QueryRowContext(ctx, `SELECT version, steps_json, created_at FROM library_pipelines WHERE library_id = ?
		ORDER BY version DESC LIMIT 1`, lib.ID).Scan(&version, &raw, &created)
	if err == sql.ErrNoRows {
		return &Pipeline{Default: true, Steps: DefaultSteps(lib.Chunks)}, nil
	}
	if err != nil {
		return nil, err
	}
	p := &Pipeline{Version: version}
	if err := json.Unmarshal([]byte(raw), &p.Steps); err != nil {
		return nil, fmt.Errorf("stored pipeline of %s: %w", lib.ID, err)
	}
	t := time.UnixMilli(created)
	p.CreatedAt = &t
	return p, nil
}

func (s *Service) withInfo(lib *Library, p *Pipeline) {
	for i := range p.Steps {
		if p.Steps[i].Type == StepEmbed {
			p.Steps[i].Info = &StepNotice{Model: lib.EmbeddingModel}
		}
	}
}

// GetPipeline returns the library's pipeline. Viewers may read it.
func (s *Service) GetPipeline(ctx context.Context, orbitID, libraryID, actor string) (*Pipeline, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleViewer); err != nil {
		return nil, err
	}
	lib, err := s.library(ctx, orbitID, libraryID)
	if err != nil {
		return nil, err
	}
	if err := requireInternal(lib); err != nil {
		return nil, err
	}
	p, err := s.currentPipeline(ctx, lib)
	if err != nil {
		return nil, err
	}
	s.withInfo(lib, p)
	if err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM documents WHERE library_id = ? AND pipeline_version <> ?`, lib.ID, p.Version).Scan(&p.Outdated); err != nil {
		return nil, err
	}
	return p, nil
}

// SavePipeline stores steps as the library's next pipeline version. Editors
// and above may. Documents keep their passages until they are reprocessed.
func (s *Service) SavePipeline(ctx context.Context, orbitID, libraryID, actor string, steps []PipelineStep) (*Pipeline, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return nil, err
	}
	lib, err := s.library(ctx, orbitID, libraryID)
	if err != nil {
		return nil, err
	}
	if err := requireInternal(lib); err != nil {
		return nil, err
	}
	p, err := s.checkPipeline(ctx, orbitID, steps)
	if err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(p.Steps)
	if len(raw) > maxPipelineJSON {
		return nil, validation("steps", "too_long", "the pipeline is too large")
	}
	chunks, _ := json.Marshal(p.settings())
	now := s.opt.Now().UnixMilli()
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		var cur int
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM library_pipelines WHERE library_id = ?`, libraryID).Scan(&cur); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO library_pipelines(library_id, version, steps_json, created_by, created_at) VALUES (?, ?, ?, ?, ?)`,
			libraryID, cur+1, string(raw), actor, now); err != nil {
			return err
		}
		// The library settings page shows the same cutting settings.
		if _, err := tx.ExecContext(ctx, `UPDATE libraries SET chunk_json = ?, updated_at = ? WHERE id = ?`, string(chunks), now, libraryID); err != nil {
			return err
		}
		return audit(ctx, tx, orbitID, actor, "library.pipeline.save", libraryID, now)
	})
	if err != nil {
		return nil, err
	}
	if l, err := s.library(ctx, orbitID, libraryID); err == nil {
		s.opt.Notify(orbitID, "library.updated", l)
	}
	return s.GetPipeline(ctx, orbitID, libraryID, actor)
}

// ReprocessPipeline runs the library's current pipeline over every document
// again, through the indexing jobs. It returns how many documents were queued.
func (s *Service) ReprocessPipeline(ctx context.Context, orbitID, libraryID, actor string) (int, error) {
	if err := s.require(ctx, orbitID, actor, identity.RoleEditor); err != nil {
		return 0, err
	}
	lib, err := s.library(ctx, orbitID, libraryID)
	if err != nil {
		return 0, err
	}
	if err := requireInternal(lib); err != nil {
		return 0, err
	}
	now := s.opt.Now().UnixMilli()
	var ids []string
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		var err error
		if ids, err = requeueAll(ctx, tx, libraryID, now); err != nil {
			return err
		}
		return audit(ctx, tx, orbitID, actor, "library.pipeline.reprocess", libraryID, now)
	})
	if err != nil {
		return 0, err
	}
	s.enqueue(ctx, ids)
	for _, id := range ids {
		if d, err := s.document(ctx, s.db.R, orbitID, libraryID, id); err == nil {
			s.opt.Notify(orbitID, "document.updated", d)
		}
	}
	return len(ids), nil
}

// --- validation ---

var stepRank = map[string]int{StepExtract: 0, StepClean: 1, StepSplit: 2, StepLLM: 3, StepMetadata: 3, StepEmbed: 4}

// checkPipeline validates steps and returns them as a normalized pipeline:
// extract first, embed last, clean before split, split before the model and
// metadata steps (which may swap places), each step at most once.
func (s *Service) checkPipeline(ctx context.Context, orbitID string, in []PipelineStep) (*Pipeline, error) {
	if len(in) == 0 || len(in) > 12 {
		return nil, validation("steps", "invalid", "a pipeline has between one and twelve steps")
	}
	seen := map[string]bool{}
	last := -1
	out := &Pipeline{Steps: make([]PipelineStep, 0, len(in))}
	for _, st := range in {
		rank, ok := stepRank[st.Type]
		switch {
		case !ok:
			return nil, validation("steps", "invalid", "unknown step "+st.Type)
		case seen[st.Type]:
			return nil, validation("steps", "duplicate", "each step can be used once: "+st.Type)
		case rank < last:
			return nil, validation("steps", "order", "steps are out of order: extract, clean, split, model and metadata, embed")
		}
		seen[st.Type] = true
		last = rank
		st.Info = nil
		switch st.Type {
		case StepExtract, StepEmbed:
			st.Enabled = true
		case StepSplit:
			st.Enabled = true
		}
		var err error
		if st, err = s.checkStep(ctx, orbitID, st); err != nil {
			return nil, err
		}
		out.Steps = append(out.Steps, st)
	}
	if !seen[StepExtract] || !seen[StepSplit] || !seen[StepEmbed] || out.Steps[0].Type != StepExtract || out.Steps[len(out.Steps)-1].Type != StepEmbed {
		return nil, validation("steps", "required", "a pipeline needs extract first, split, and embed last")
	}
	if llm := out.step(StepLLM); llm != nil && llm.Enabled && llm.LLM.Task == TaskQA && out.step(StepSplit).Split.Mode != SplitGeneral {
		return nil, validation("llm.task", "invalid", "question-answer pairs work with the general split")
	}
	return out, nil
}

func (s *Service) checkStep(ctx context.Context, orbitID string, st PipelineStep) (PipelineStep, error) {
	switch st.Type {
	case StepClean:
		c := CleanStep{}
		if st.Clean != nil {
			c = *st.Clean
		}
		if len(c.Rules) > maxCleanRules {
			return st, validation("clean.rules", "too_many", fmt.Sprintf("at most %d replace rules", maxCleanRules))
		}
		rules := make([]ReplaceRule, 0, len(c.Rules))
		for _, r := range c.Rules {
			if r.Pattern == "" {
				continue
			}
			if utf8.RuneCountInString(r.Pattern) > maxRuleLen || utf8.RuneCountInString(r.Replace) > maxRuleLen {
				return st, validation("clean.rules", "too_long", fmt.Sprintf("a rule is at most %d characters", maxRuleLen))
			}
			if _, err := regexp.Compile(r.Pattern); err != nil {
				return st, validation("clean.rules", "invalid", "not a valid regular expression: "+r.Pattern)
			}
			rules = append(rules, r)
		}
		c.Rules = rules
		st.Clean = &c
	case StepSplit:
		c := SplitStep{Mode: SplitGeneral, MaxTokens: DefaultChunks.MaxTokens, Overlap: DefaultChunks.Overlap}
		if st.Split != nil {
			c = *st.Split
		}
		switch c.Mode {
		case SplitGeneral, SplitParentChild:
		default:
			return st, validation("split.mode", "invalid", "split mode is general or parent_child")
		}
		if utf8.RuneCountInString(c.Separator) > 20 || utf8.RuneCountInString(c.Parent.Separator) > 20 {
			return st, validation("separator", "too_long", "separator is longer than 20 characters")
		}
		cs := ChunkSettings{Mode: ModePlain, MaxTokens: c.MaxTokens, Overlap: c.Overlap, Separator: c.Separator}
		if c.Mode == SplitParentChild {
			cs.Mode, cs.Parent = ModeParentChild, c.Parent
		}
		cs = cs.normalized()
		c.MaxTokens, c.Overlap = cs.MaxTokens, cs.Overlap
		if c.Mode == SplitParentChild {
			c.Parent = cs.Parent
		} else {
			c.Parent = ParentSettings{By: DefaultParent.By, MaxTokens: DefaultParent.MaxTokens}
		}
		st.Split = &c
	case StepLLM:
		c := LLMStep{Task: TaskSummary, Language: "auto", PerChunk: 5}
		if st.LLM != nil {
			c = *st.LLM
		}
		switch c.Task {
		case TaskSummary, TaskQA:
		default:
			return st, validation("llm.task", "invalid", "the model step summarizes (summary) or writes question-answer pairs (qa)")
		}
		switch c.Language {
		case "ru", "en":
		default:
			c.Language = "auto"
		}
		if c.PerChunk <= 0 {
			c.PerChunk = 5
		}
		c.PerChunk = min(c.PerChunk, 10)
		c.Model = strings.TrimSpace(c.Model)
		if st.Enabled {
			switch {
			case c.CredentialID == "" || c.Model == "":
				return st, validation("llm.model", "required", "choose a provider and a chat model for the model step")
			case len(c.Model) > 200:
				return st, validation("llm.model", "too_long", "model name is too long")
			}
			var n int
			if err := s.db.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM provider_credentials WHERE id = ? AND orbit_id = ?`, c.CredentialID, orbitID).Scan(&n); err != nil {
				return st, err
			}
			if n == 0 {
				return st, validation("llm.model", "not_found", "provider not found")
			}
		}
		st.LLM = &c
	case StepMetadata:
		if len(st.Meta) > maxMetaPairs {
			return st, validation("metadata", "too_many", fmt.Sprintf("at most %d metadata keys", maxMetaPairs))
		}
		seen := map[string]bool{}
		pairs := make([]MetaPair, 0, len(st.Meta))
		for _, p := range st.Meta {
			p.Key, p.Value = strings.TrimSpace(p.Key), strings.TrimSpace(p.Value)
			if p.Key == "" && p.Value == "" {
				continue
			}
			switch {
			case !meta.ValidKey(p.Key) || meta.IsBuiltin(p.Key):
				return st, validation("metadata", "bad_key", fmt.Sprintf("%q is not a valid key: use lowercase latin letters, digits and _, starting with a letter", p.Key))
			case seen[p.Key]:
				return st, validation("metadata", "duplicate", "a key is used twice: "+p.Key)
			case utf8.RuneCountInString(p.Value) > meta.MaxStringLen:
				return st, validation("metadata", "too_long", fmt.Sprintf("values are at most %d characters", meta.MaxStringLen))
			}
			seen[p.Key] = true
			pairs = append(pairs, p)
		}
		st.Meta = pairs
	}
	return st, nil
}
