package roost

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Run the generated registration function. It must hand accountctl the host's exact config,
// not guess a default endpoint or put credentials from the config on the process command line.
func TestDevRunRegistersTheGameServerUsingTheAccountHostsConfig(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the generated dev scripts target POSIX sh")
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh on PATH")
	}
	script := renderDevRun(DefaultManifest("planet", "example.com/planet", []string{"game"}, nil, nil))
	start := strings.Index(script, "register_game_server() {\n")
	if start < 0 {
		t.Fatal("deploy/dev/run.sh has no register_game_server function")
	}
	end := strings.Index(script[start:], "\n}\n")
	if end < 0 {
		t.Fatal("register_game_server is not terminated")
	}
	function := script[start : start+end+len("\n}\n")]
	dir := t.TempDir()
	for _, sub := range []string{"cmd/accountctl", "configs/service", "stub"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeFile := func(rel, body string, mode os.FileMode) {
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("configs/service/config.account.yaml", "etcd:\n  endpoints_env: TEST_ENDPOINTS\n  username: test\n  password: not-for-argv\nredis:\n  db: 13\naccount:\n  key_prefix: other\n", 0o600)
	writeFile("stub/go", "#!/bin/sh\nprintf '%s\\n' \"$@\" >args\n", 0o755)
	writeFile("register.sh", "set -eu\nSID=1000\n"+function+"register_game_server\n", 0o644)
	cmd := exec.Command("sh", "register.sh")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "PATH="+filepath.Join(dir, "stub")+string(os.PathListSeparator)+os.Getenv("PATH"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("register_game_server: %v\n%s", err, out)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "args"))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(raw); got != "run\n./cmd/accountctl\n-config\nconfigs/service/config.account.yaml\nupsert-server\n-sid\n1000\n" {
		t.Fatalf("register_game_server arguments: %q", got)
	}
}

// The game is the business service players connect to, not the first business
// service by name: a project that adds another business service named before
// it (game-demo's alliance service) must still run its second local process,
// its activity group and its stop budgets for the game.
func TestFirstBusinessServiceIsThePlayerAccessService(t *testing.T) {
	m := Manifest{
		Services: map[string]ServiceSpec{
			"account":  {Framework: "account"},
			"alliance": {Mods: []string{"nest"}},
			"game":     {Mods: []string{"nest"}},
		},
		Access: map[string]AccessSpec{"player": {Service: "game"}},
	}
	if got := firstBusinessService(m); got != "game" {
		t.Fatalf("firstBusinessService = %q, want the player access service game", got)
	}
	delete(m.Access, "player")
	if got := firstBusinessService(m); got != "alliance" {
		t.Fatalf("without player access: firstBusinessService = %q, want the first business service by name", got)
	}
}
