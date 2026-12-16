package marketplace

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"mercury/internal/connector"
)

// InputField is something the person must give before an entry can be installed.
type InputField struct {
	// Kind is secret (the key or token), username, or env (a plugin setting or
	// an environment variable of a local MCP server).
	Kind     string `json:"kind"`
	Name     string `json:"name"`
	Label    string `json:"label,omitempty"`
	Secret   bool   `json:"secret,omitempty"`
	Required bool   `json:"required"`
}

// InputRequired means the install needs more from the person; nothing was
// created (a plugin file may have been stored, which is harmless).
type InputRequired struct{ Fields []InputField }

func (e *InputRequired) Error() string { return "more input is needed to install this entry" }

// Input is what the person gives when installing a connector entry.
type Input struct {
	// Name overrides the entry's name for the connector.
	Name string
	Lang string
	// Secret is the key or token of an MCP server or an API.
	Secret   *string
	Username string
	// Env holds the settings of a plugin, or the variables of a local MCP server.
	Env map[string]string
	// Update replaces what an earlier install made instead of adding a second connector.
	Update bool
}

// Outcome is what an install did.
type Outcome struct {
	// Status is installed or updated.
	Status    string
	Connector *connector.Connector
	Install   Install
}

// IsConnector reports whether an entry installs as a connector.
func IsConnector(kind string) bool {
	return kind == KindPlugin || kind == KindMCP || kind == KindOpenAPI
}

func lang(l string) string {
	if l == "en" {
		return "en"
	}
	return "ru"
}

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// Draft is the connector an entry would create, without anything secret:
// what the console shows before the person adds a key.
type Draft struct {
	Kind        string           `json:"kind"`
	Name        string           `json:"name"`
	Description string           `json:"description"`
	Config      connector.Config `json:"config"`
	// Fields are what the person still has to give.
	Fields []InputField `json:"fields"`
}

// DraftOf builds the draft of a connector entry.
func DraftOf(it Item, l string) *Draft {
	if !IsConnector(it.Kind) {
		return nil
	}
	in, fields := connectorInput(it, Input{Lang: l}, false)
	d := &Draft{Kind: in.Kind, Name: in.Name, Description: in.Description, Config: in.Config, Fields: fields}
	if d.Fields == nil {
		d.Fields = []InputField{}
	}
	return d
}

// connectorInput turns an entry into the connector input and lists the fields
// still missing (not asked for when updating: the stored values stay).
func connectorInput(it Item, in Input, update bool) (connector.Input, []InputField) {
	l := lang(in.Lang)
	out := connector.Input{
		Name:        clip(firstNonEmpty(strings.TrimSpace(in.Name), it.Name.For(l)), 80),
		Description: clip(it.Description.For(l), 500),
		Secret:      in.Secret,
	}
	var need []InputField
	src := it.Source
	cfg := connector.Config{Auth: firstNonEmpty(src.Auth, "none"), AuthName: src.AuthName, Username: strings.TrimSpace(in.Username)}
	switch it.Kind {
	case KindMCP:
		if src.Transport == "stdio" {
			out.Kind = connector.KindMCPStdio
			cfg = connector.Config{Auth: "none", Command: src.Command, Args: src.Args, EnvNames: src.Env}
			out.Env = in.Env
			if !update {
				labels := map[string]ConfigHint{}
				for _, c := range src.Config {
					labels[c.Key] = c
				}
				for _, n := range src.Env {
					if strings.TrimSpace(in.Env[n]) == "" {
						need = append(need, InputField{Kind: "env", Name: n, Label: labels[n].Label, Secret: true, Required: true})
					}
				}
			}
		} else {
			out.Kind = connector.KindMCP
			cfg.URL = src.URL
		}
	case KindOpenAPI:
		out.Kind = connector.KindOpenAPI
		cfg.SpecURL, cfg.URL = src.SpecURL, src.URL
	}
	if out.Kind != connector.KindMCPStdio && !update {
		switch cfg.Auth {
		case "bearer", "header", "query", "basic":
			if in.Secret == nil || strings.TrimSpace(*in.Secret) == "" {
				need = append(need, InputField{Kind: "secret", Name: "secret", Secret: true, Required: true})
			}
			if cfg.Auth == "basic" && cfg.Username == "" {
				need = append(need, InputField{Kind: "username", Name: "username", Required: true})
			}
		}
	}
	out.Config = cfg
	return out, need
}

func firstNonEmpty(a ...string) string {
	for _, s := range a {
		if s != "" {
			return s
		}
	}
	return ""
}

// InstallConnector installs a plugin, MCP or OpenAPI entry as a connector of
// the orbit. The connector service checks the actor's role (admins, or whoever the orbit's plugin policy names for plugins).
// Plugins are downloaded (or read from the binary), checked against the
// sha256 of the index and only then handed to the connector service.
func (s *Service) InstallConnector(ctx context.Context, orbitID, actor string, it Item, in Input) (*Outcome, error) {
	if s.o.Connectors == nil {
		return nil, ErrOff
	}
	if !IsConnector(it.Kind) {
		return nil, ErrNotInstallable
	}
	prev, err := s.Installed(ctx, orbitID, it.ID)
	if err != nil {
		return nil, err
	}
	update := in.Update && prev != nil && prev.RefKind == "connector"
	if prev != nil && prev.RefKind == "connector" && !update {
		return nil, ErrAlreadyInstalled
	}

	var ci connector.Input
	if it.Kind == KindPlugin {
		// The orbit's plugin policy decides before anything is downloaded.
		if err := s.o.Connectors.CheckPluginInstall(ctx, orbitID, actor); err != nil {
			return nil, err
		}
		data, err := s.Artifact(ctx, it.Entry)
		if err != nil {
			return nil, err
		}
		up, err := s.o.Connectors.UploadPlugin(ctx, orbitID, actor, bytes.NewReader(data), nil)
		if err != nil {
			return nil, err
		}
		if !update {
			if need := missingSettings(up.Manifest, in.Env); len(need) > 0 {
				return nil, &InputRequired{Fields: need}
			}
		}
		spec, _ := json.Marshal(up.Manifest)
		ci = connector.Input{Kind: connector.KindPlugin, Name: clip(firstNonEmpty(strings.TrimSpace(in.Name), it.Name.For(lang(in.Lang))), 80),
			Description: clip(it.Description.For(lang(in.Lang)), 500), Config: connector.Config{PluginSHA: up.SHA256}, Spec: string(spec), Env: in.Env}
	} else {
		var need []InputField
		if ci, need = connectorInput(it, in, update); len(need) > 0 {
			return nil, &InputRequired{Fields: need}
		}
	}

	var c *connector.Connector
	status := "installed"
	if update {
		cur, err := s.o.Connectors.Get(ctx, orbitID, actor, prev.RefID)
		if err != nil {
			return nil, err
		}
		ci.Name, ci.Description = cur.Name, cur.Description // the person may have renamed it
		if c, err = s.o.Connectors.Update(ctx, orbitID, actor, prev.RefID, ci); err != nil {
			return nil, err
		}
		status = "updated"
	} else if c, err = s.o.Connectors.Create(ctx, orbitID, actor, ci); err != nil {
		return nil, err
	}
	rec := Install{EntryID: it.ID, Kind: it.Kind, Version: it.Version, RefKind: "connector", RefID: c.ID, RefName: c.Name}
	if err := s.Record(ctx, orbitID, actor, rec); err != nil {
		return nil, err
	}
	got, err := s.Installed(ctx, orbitID, it.ID)
	if err != nil || got == nil {
		got = &rec
	}
	return &Outcome{Status: status, Connector: c, Install: *got}, nil
}

// missingSettings lists the required settings of a plugin that were not given.
func missingSettings(m connector.PluginManifest, env map[string]string) []InputField {
	var out []InputField
	for _, k := range m.Permissions.Config {
		if k.Required && strings.TrimSpace(env[k.Key]) == "" {
			out = append(out, InputField{Kind: "env", Name: k.Key, Label: k.Label, Secret: k.Secret, Required: true})
		}
	}
	return out
}
