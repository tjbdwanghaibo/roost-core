package roost

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// A manifest from before lobby.uses existed, including realistic project-owned
// settings. Neither loading it nor an ordinary sync is a migration.
func legacyLobby(t *testing.T, withAliasedOwner bool) (string, Manifest) {
	t.Helper()
	root := t.TempDir()
	m := DefaultManifest("party", "example.com/party", nil, nil, nil)
	m.Services = map[string]ServiceSpec{
		"auth": {Framework: "account"}, "hall": {Framework: "lobby"}, "relay": {Framework: "relay"},
	}
	if withAliasedOwner {
		m.Services["scores"] = ServiceSpec{Framework: "rank"}
	}
	m = m.withPortBlocks()
	raw, err := m.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	writeProjectFile(t, root, ManifestName, string(raw))
	syncProject(t, root)
	if _, err := configureAccountForLobbyRelay(root, m, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got := readProjectFile(t, root, ManifestName); got != string(raw) {
		t.Fatal("sync changed legacy manifest")
	}
	if body := readProjectFile(t, root, "internal/bootstrap/generated.go"); strings.Contains(body, "svcrank.NewClientMod()") {
		t.Fatal("sync implicitly upgraded a legacy lobby")
	}
	return root, m
}

func TestLobbyRankExplicitUpgrade(t *testing.T) {
	for _, aliased := range []bool{false, true} {
		owner := "rank"
		if aliased {
			owner = "scores"
		}
		t.Run(owner, func(t *testing.T) {
			root, old := legacyLobby(t, aliased)
			// Use a non-generated shutdown value as well as a custom listener. The
			// normal generated shutdown block alone may follow the new Mod count.
			preserved := map[string]string{}
			for _, svc := range sortedServiceNames(old) {
				for _, rel := range serviceConfigRels(svc) {
					body := readProjectFile(t, root, rel)
					if svc == "hall" {
						body = strings.Replace(body, "  total_timeout: "+serviceShutdownPlan(old, svc).total.String()+"\n", "  total_timeout: 2m # operator shutdown budget\n", 1)
						body = strings.Replace(body, "0.0.0.0:8081", "0.0.0.0:8188", 1)
					}
					preserved[rel] = body + "# operator note\n"
				}
			}
			for _, rel := range []string{"services/hall/collaborators.go", "services/auth/collaborators.go"} {
				preserved[rel] = readProjectFile(t, root, rel) + "\n// project-owned implementation\n"
			}
			for rel, body := range preserved {
				writeProjectFile(t, root, rel, body)
			}
			var out bytes.Buffer
			if err := Run([]string{"add", "lobby", "hall", "-root", root}, &out, &out); err != nil {
				t.Fatal(err, out.String())
			}
			m, err := LoadManifest(root)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(servicesHosting(m, "rank"), []string{owner}) || !slices.Equal(m.Services["hall"].Uses, []string{owner}) || m.Services["lobby"].Framework != "" {
				t.Fatalf("wrong services after upgrade: %+v", m.Services)
			}
			for name := range old.Services {
				if portsOf(m, name) != portsOf(old, name) {
					t.Errorf("moved ports of %s", name)
				}
			}
			for rel, want := range preserved {
				if got := readProjectFile(t, root, rel); got != want {
					t.Errorf("upgrade rewrote %s:\n%s", rel, firstLineDifference(want, got))
				}
			}
			body := readProjectFile(t, root, "internal/bootstrap/generated.go")
			if strings.Count(body, "svcrank.NewMod(") != 1 || strings.Count(body, "svcrank.NewClientMod()") != 1 {
				t.Fatal("must have exactly one owner and one caller")
			}
			if !strings.Contains(body, `a.RegisterServer(app.ServiceName("hall"), svclobby.NewServer()`) || !strings.Contains(body, `accountClientFor{svcaccount.NewClientMod(), "auth"}`) {
				t.Fatal("lost lobby or account alias")
			}
			if aliased && (!strings.Contains(body, `a.RegisterServer(app.ServiceName("scores"), svcrank.NewServer()`) || !strings.Contains(body, `rankClientFor{svcrank.NewClientMod(), "scores"}`)) {
				t.Fatal("did not reuse aliased rank owner")
			}
			for _, item := range checkLobbyRelay(root, m) {
				if item.Status != StatusOK {
					t.Errorf("%+v", item)
				}
			}
			digest := moduleProjectDigest(t, root)
			paths, err := Add(root, AddOptions{Kind: "lobby", Name: "hall"})
			if err != nil || len(paths) != 0 || digest != moduleProjectDigest(t, root) {
				t.Fatalf("second upgrade: %v, %v", paths, err)
			}
		})
	}
}

// Even a not-yet-synced hand-declared owner (no port_block) is reused. If
// app-owned config cannot be merged, no manifest change or orphan owner is left.
func TestLobbyRankAddIsAtomicAndReusesUnsyncedOwner(t *testing.T) {
	root, old := legacyLobby(t, false)
	path := "configs/service/config.auth.yaml"
	original := readProjectFile(t, root, path)
	writeProjectFile(t, root, path, strings.Replace(original, "  services:\n", "  services: {}\n  obsolete:\n", 1))
	manual, err := LoadManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	manual.Services["scores"] = ServiceSpec{Framework: "rank"}
	// Marshal the parsed YAML fields directly: Manifest.Marshal would assign scores
	// a port_block, hiding the unsynced-owner condition this fixture must reproduce.
	raw, err := yaml.Marshal(manual)
	if err != nil {
		t.Fatal(err)
	}
	writeProjectFile(t, root, ManifestName, string(raw))
	digest := moduleProjectDigest(t, root)
	if _, err := Add(root, AddOptions{Kind: "lobby", Name: "foyer"}); err == nil || !strings.Contains(err.Error(), path+": account.services must use block-map YAML") {
		t.Fatalf("expected account.services merge conflict in %s, got %v", path, err)
	}
	if digest != moduleProjectDigest(t, root) {
		t.Fatal("failed add left a partial manifest/config/bootstrap change")
	}
	writeProjectFile(t, root, path, original)
	if _, err := Add(root, AddOptions{Kind: "lobby", Name: "foyer"}); err != nil {
		t.Fatal(err)
	}
	m, err := LoadManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(m.Services["foyer"].Uses, []string{"scores"}) || len(m.Services["hall"].Uses) != 0 || !slices.Equal(servicesHosting(m, "rank"), []string{"scores"}) {
		t.Fatalf("unexpected rank clients/owners: %+v", m.Services)
	}
	for svc := range old.Services {
		if portsOf(old, svc) != portsOf(m, svc) {
			t.Errorf("moved existing service %s", svc)
		}
	}
}

func TestLobbyRankNameConflictDoesNotOverwriteBusinessService(t *testing.T) {
	root, m := legacyLobby(t, false)
	m.Services["rank"] = ServiceSpec{Mods: []string{"configdata"}}
	raw, err := m.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	writeProjectFile(t, root, ManifestName, string(raw))
	digest := moduleProjectDigest(t, root)
	if _, err := Add(root, AddOptions{Kind: "lobby", Name: "hall"}); err == nil || !strings.Contains(err.Error(), "framework: rank") {
		t.Fatal("expected conflict and recovery guidance, got", err)
	}
	if digest != moduleProjectDigest(t, root) {
		t.Fatal("conflict overwrote business files")
	}
}

func TestLobbyRankManagerHookIsOptInAndBusinessOwned(t *testing.T) {
	root, _ := newLobbyProject(t)
	const hook = "services/lobby/managers.go"
	if _, err := os.Stat(filepath.Join(root, hook)); !os.IsNotExist(err) {
		t.Fatal("fresh lobby must not install manager")
	}
	if stderr, err := runCLI(t, "add", "mod", "manager", "-service", "lobby", "-root", root); err != nil {
		t.Fatal(err, stderr)
	}
	if body := readProjectFile(t, root, hook); !strings.Contains(body, "func Managers() []app.IManager") || strings.Contains(body, generatedHeader) {
		t.Fatal("not a business-owned manager hook")
	}
	if !strings.Contains(readProjectFile(t, root, "internal/bootstrap/generated.go"), "kitmanager.NewManagerMod(serviceLobby.Managers()...)") {
		t.Fatal("missing manager registration")
	}
	custom := readProjectFile(t, root, hook) + "\n// Implemented by the lobby team.\n"
	writeProjectFile(t, root, hook, custom)
	syncProject(t, root)
	if got := readProjectFile(t, root, hook); got != custom {
		t.Fatal("sync overwrote lobby manager code")
	}
}

func TestLobbyRankAliasesDoNotMigrateUnrelatedServices(t *testing.T) {
	m := DefaultManifest("party", "example.com/party", []string{"game"}, []string{"configdata"}, nil)
	m.Services["auth"] = ServiceSpec{Framework: "account"}
	m.Services["hall"] = ServiceSpec{Framework: "lobby"}
	m.Services["scores"] = ServiceSpec{Framework: "rank"}
	m.Services["social"] = ServiceSpec{Framework: "chat"}
	m.Services["queue"] = ServiceSpec{Framework: "match"}
	game := m.Services["game"]
	game.Uses = []string{"social", "scores", "queue"}
	m.Services["game"] = game
	before := renderBootstrap(m)
	if strings.Contains(before, "ClientFor{") || !strings.Contains(before, "a.RegisterServer(app.ServiceName(domainrank.ServiceType), svcrank.NewServer()") || !strings.Contains(before, "a.RegisterServer(svclobby.ServiceName, svclobby.NewServer()") {
		t.Fatal("changed CLI/targets of project without lobby→rank")
	}
	m.Services["hall"] = ServiceSpec{Framework: "lobby", Uses: []string{"scores"}}
	after := renderBootstrap(m)
	for _, unchanged := range []string{"a.RegisterServer(app.ServiceName(domainchat.ServiceType), svcchat.NewServer()", "a.RegisterServer(app.ServiceName(domainmatch.ServiceType), svcmatch.NewServer()", "svcchat.NewClientMod()", "svcmatch.NewClientMod()"} {
		if !strings.Contains(before, unchanged) || !strings.Contains(after, unchanged) {
			t.Errorf("unexpected change to %s", unchanged)
		}
	}
	if strings.Contains(after, "chatClientFor") || strings.Contains(after, "matchClientFor") || strings.Count(after, `rankClientFor{svcrank.NewClientMod(), "scores"}`) != 2 {
		t.Fatal("wrong alias scope for existing consumers")
	}
}

func TestLobbyRankAliasGeneratedDoctorProcess(t *testing.T) {
	if testing.Short() {
		t.Skip("builds generated process against the local checkout")
	}
	root, _ := legacyLobby(t, true)
	if _, err := Add(root, AddOptions{Kind: "lobby", Name: "hall"}); err != nil {
		t.Fatal(err)
	}
	useLocalRoostCore(t, root)
	p, cleanup := newProjectProcess(context.Background(), root)
	defer cleanup()
	for _, svc := range []string{"auth", "hall", "relay", "scores"} {
		if err := p.checkConfig(svc, serviceConfigRels(svc)[0]); err != nil {
			t.Errorf("doctor --check-config %s: %v", svc, err)
		}
		schema, err := p.schema(svc)
		if err != nil {
			t.Fatal(err)
		}
		client, callsRank := schema.Lookup("rank.service_type")
		_, ownsRank := schema.Lookup("rank.key_prefix")
		if callsRank != (svc == "hall") || ownsRank != (svc == "scores") || (callsRank && client.Default != "scores") {
			t.Errorf("%s: rank client %+v (%v), owner %v", svc, client, callsRank, ownsRank)
		}
	}
}
