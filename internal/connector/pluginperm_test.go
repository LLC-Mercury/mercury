package connector

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"

	"mercury/internal/identity"
)

// permService is setupPlugins with one account of every role.
func permService(t *testing.T) *Service {
	t.Helper()
	s := setupPlugins(t, false)
	s.roles = roles{"owner": identity.RoleOwner, "admin": identity.RoleAdmin, "editor": identity.RoleEditor, "viewer": identity.RoleViewer}
	return s
}

func setInstall(t *testing.T, s *Service, policy string) {
	t.Helper()
	if _, err := s.SetPluginSettings(context.Background(), "o1", "owner", PluginSettings{InstallPolicy: policy, DebugPolicy: DebugOff}); err != nil {
		t.Fatal(err)
	}
}

func TestPluginPolicyDefaultsAndWho(t *testing.T) {
	s := permService(t)
	ctx := context.Background()
	set, err := s.PluginSettings(ctx, "o1", "viewer")
	if err != nil || set.InstallPolicy != InstallAdmins || set.DebugPolicy != DebugOff {
		t.Fatalf("defaults: %+v %v", set, err)
	}
	// Only an owner changes the setting.
	for _, who := range []string{"admin", "editor", "viewer", "stranger"} {
		if _, err := s.SetPluginSettings(ctx, "o1", who, PluginSettings{InstallPolicy: InstallEditors, DebugPolicy: DebugOff}); !errors.Is(err, identity.ErrForbidden) {
			t.Fatalf("%s changed the policy: %v", who, err)
		}
	}
	for _, bad := range []PluginSettings{{"x", DebugOff}, {InstallAdmins, "x"}, {}} {
		if _, err := s.SetPluginSettings(ctx, "o1", "owner", bad); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	if _, err := s.PluginSettings(ctx, "o1", "stranger"); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("stranger reads the policy: %v", err)
	}
}

// Every path that ends in the connector service: the upload, create, update
// and delete (the marketplace and bundles call exactly these).
func TestPluginInstallPolicyPerRole(t *testing.T) {
	wasm := sample(t, "extismtest")
	allowed := map[string]map[string]bool{
		InstallOwners:  {"owner": true},
		InstallAdmins:  {"owner": true, "admin": true},
		InstallEditors: {"owner": true, "admin": true, "editor": true},
	}
	for policy, ok := range allowed {
		for _, role := range []string{"owner", "admin", "editor", "viewer"} {
			t.Run(policy+"/"+role, func(t *testing.T) {
				s := permService(t)
				ctx := context.Background()
				setInstall(t, s, policy)
				want := func(err error, what string) {
					t.Helper()
					if ok[role] && err != nil {
						t.Fatalf("%s as %s under %s: %v", what, role, policy, err)
					}
					if !ok[role] && !errors.Is(err, identity.ErrForbidden) {
						t.Fatalf("%s as %s under %s: want forbidden, got %v", what, role, policy, err)
					}
				}
				// Upload (file upload and marketplace both start here).
				up, err := s.UploadPlugin(ctx, "o1", role, bytes.NewReader(wasm), nil)
				want(err, "upload")
				if err != nil {
					// Someone who may install prepares a plugin to try the rest.
					if up, err = s.UploadPlugin(ctx, "o1", "owner", bytes.NewReader(wasm), nil); err != nil {
						t.Fatal(err)
					}
				}
				spec, _ := json.Marshal(up.Manifest)
				in := Input{Kind: KindPlugin, Name: "P", Config: Config{PluginSHA: up.SHA256}, Spec: string(spec)}
				c, err := s.Create(ctx, "o1", role, in)
				want(err, "create")
				if err != nil {
					in.Name = "Q"
					c, err = s.Create(ctx, "o1", "owner", in)
					if err != nil {
						t.Fatal(err)
					}
				}
				in.Name = "Renamed"
				_, err = s.Update(ctx, "o1", role, c.ID, in)
				want(err, "update")
				err = s.Delete(ctx, "o1", role, c.ID)
				want(err, "delete")
			})
		}
	}
}

// A plugin policy does not loosen other kinds of connectors.
func TestPluginPolicyDoesNotLoosenOtherConnectors(t *testing.T) {
	s := permService(t)
	setInstall(t, s, InstallEditors)
	in := Input{Kind: KindWebSearch, Name: "Search", Config: Config{Search: "tavily"}, Secret: strPtr("key-1234567890123")}
	if _, err := s.Create(context.Background(), "o1", "editor", in); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("editor created a search connector: %v", err)
	}
	// Deleting a connector that is not there stays admin work too.
	if err := s.Delete(context.Background(), "o1", "editor", "nope"); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("editor delete of unknown: %v", err)
	}
	if err := s.Delete(context.Background(), "o1", "admin", "nope"); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("admin delete of unknown: %v", err)
	}
}

func strPtr(s string) *string { return &s }
