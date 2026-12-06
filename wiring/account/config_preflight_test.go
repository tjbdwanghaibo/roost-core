package account

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/framework/app"
)

// These tests exercise the binary's command handlers; nothing is started or bound.
func accountConfigCommand(t *testing.T, mod app.Mod, flag, path string) (string, error) {
	t.Helper()
	a := app.New("fixture", "").RegisterServer("account", NewServer(), mod)
	var out bytes.Buffer
	a.RootCmd().SetOut(&out)
	a.RootCmd().SetArgs([]string{"account", flag, "--config", path})
	err := a.Execute()
	return out.String(), err
}

const hostTestBase = "sid: 1000\naccount:\n  key_prefix: fixture\n  session_secret: test-only-value\n"
const oneGame = "  games:\n    main:\n      token_ttl: 2h\n"

func writeAccountTestConfig(t *testing.T, text string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "account.yaml")
	if err := os.WriteFile(p, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestHostedAccountDirectoryPreflight(t *testing.T) {
	mod := NewMod(acceptingVerifier(), &durableAllocator{}, simpleNameRules(), nil)
	for _, tc := range []struct{ name, directory, want string }{
		{"one game", oneGame, ""},
		{"two games without default", oneGame + "    second:\n      token_ttl: 1h\n  services:\n    hall:\n      kind: lobby\n", ""},
		{"directory omitted", "", "account.games"},
		{"default entry omitted", oneGame + "  default_game: second\n", "default_game"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeAccountTestConfig(t, hostTestBase+tc.directory)
			cfg, _, err := app.LoadConfigFile(path)
			if err != nil {
				t.Fatal(err)
			}
			_, check := accountConfigCommand(t, mod, "--check-config", path)
			for name, got := range map[string]error{"preflight": check, "init": mod.Init(cfg)} {
				if tc.want == "" && got != nil || tc.want != "" && (got == nil || !strings.Contains(got.Error(), tc.want)) {
					t.Errorf("%s: expected success=%t or diagnostic naming %q; got success=%t", name, tc.want == "", tc.want, got == nil)
				}
			}
		})
	}
}

type rosterConfig struct {
	Zone string `config:"roster.assembly_zone"`
}

// Deliberately a struct rule, not a required tag: checking just exported Keys is insufficient.
func (c *rosterConfig) ValidateConfig(bool) error {
	if c.Zone == "" {
		return errors.New("roster.assembly_zone is missing")
	}
	return nil
}

type rosterAllocator struct{ durableAllocator }

func (*rosterAllocator) ConfigSchema() app.ConfigSchema { return app.SchemaOf(rosterConfig{}) }
func (*rosterAllocator) BindRegistry(*app.Registry) error {
	panic("configuration inspection must not bind a runtime collaborator")
}

func TestHostedAccountCollaboratorPreflight(t *testing.T) {
	with := NewMod(acceptingVerifier(), &rosterAllocator{}, simpleNameRules(), nil)
	plain := NewMod(acceptingVerifier(), &durableAllocator{}, simpleNameRules(), nil)
	valid := writeAccountTestConfig(t, hostTestBase+oneGame+"roster:\n  assembly_zone: local-fixture-zone\n")
	missing := writeAccountTestConfig(t, hostTestBase+oneGame)
	for _, tc := range []struct {
		mod  app.Mod
		want bool
	}{{with, true}, {plain, false}, {new(Mod), false}, {NewClientMod(), false}} {
		for _, flag := range []string{"--print-config", "--print-config-schema"} {
			out, err := accountConfigCommand(t, tc.mod, flag, valid)
			if err != nil || strings.Contains(out, "assembly_zone") != tc.want || strings.Contains(out, "local-fixture-zone") {
				t.Errorf("%T %s: reference should show the opted-in key=%t, never its configured value", tc.mod, flag, tc.want)
			}
		}
	}
	for _, tc := range []struct {
		name, path string
		mod        app.Mod
		want       string
	}{{"installed", valid, with, ""}, {"installed missing field", missing, with, "roster.assembly_zone"},
		{"no collaborator declaration", missing, plain, ""}, {"unrelated section in another assembly", valid, plain, ""},
		{"missing host directory with contributor", writeAccountTestConfig(t, hostTestBase+"roster:\n  assembly_zone: local-fixture-zone\n"), with, "account.games"}} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := accountConfigCommand(t, tc.mod, "--check-config", tc.path)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("expected success=%t or diagnostic naming %q; got success=%t", tc.want == "", tc.want, err == nil)
			}
		})
	}
}
