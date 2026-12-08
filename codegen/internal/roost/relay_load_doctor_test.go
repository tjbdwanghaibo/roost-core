package roost

import (
	"strings"
	"testing"
)

// 配置可由应用修改。三套模板分别比较；同工程可以有不同池，地址不同不是物理库不同的证明。
func TestDoctorRelayLoadStore(t *testing.T) {
	root, m := newLobbyProject(t)
	for _, file := range serviceConfigFiles("relay") {
		t.Run(file.rel, func(t *testing.T) {
			old := readProjectFile(t, root, file.rel)
			defer writeProjectFile(t, root, file.rel, old)
			mustChange := func(s, from, to string) string {
				t.Helper()
				if strings.Count(s, from) != 1 {
					t.Fatalf("expected exactly one %q in %s", from, file.rel)
				}
				return strings.Replace(s, from, to, 1)
			}
			check := func(s string, status CheckStatus, key string) {
				t.Helper()
				writeProjectFile(t, root, file.rel, s)
				item := checkRelayLoadStore(root, m)
				if item.Status != status || !strings.Contains(item.Detail, key) || strings.Contains(item.Detail, "not-for-diagnostics") {
					t.Fatalf("%s: unexpected status or unsafe diagnostic: %s", item.Name, item.Status)
				}
			}
			db := mustChange(old, "db: 0\n", "db: 9\n")
			check(db, StatusFail, "redis.db")
			check(mustChange(db, "registry_prefix: /party/relays/", "registry_prefix: /other/relays/"), StatusOK, "")
			check(mustChange(old, "db: 0\n", "addr_env: ANOTHER_REDIS_ADDRESS\n"), StatusWarn, "redis.addr_env")
			check(mustChange(old, "db: 0\n", "cluster_addrs: ['different-seed:6379']\n"), StatusWarn, "redis.cluster_addrs")
			from := "addr: 127.0.0.1:6379"
			if file.production {
				from = "addr: CHANGE_ME:6379"
			}
			check(mustChange(old, from, "addr: redis://not-for-diagnostics@alias:6379"), StatusWarn, "redis.addr")
			check(old, StatusOK, "")
		})
	}
}

func TestRelayLoadStoreClusterSeedSets(t *testing.T) {
	root, m := newLobbyProject(t)
	for _, svc := range []string{"relay", "lobby"} {
		rel := "configs/service/config." + svc + ".yaml"
		old := readProjectFile(t, root, rel)
		seeds := "[r2:6379, r1:6379]"
		if svc == "lobby" {
			seeds = "'r1:6379,r2:6379,r2:6379'"
		}
		s := strings.Replace(old, "  db: 0\n", "  cluster_addrs: "+seeds+"\n", 1)
		if s == old {
			t.Fatal("no redis config for " + svc)
		}
		writeProjectFile(t, root, rel, s)
	}
	if item := checkRelayLoadStore(root, m); item.Status != StatusOK {
		t.Fatal(item)
	}
}

func TestGeneratedRelayRedisDeploymentAndBudget(t *testing.T) {
	root, _ := newLobbyProject(t)
	for _, svc := range []string{"relay", "lobby"} {
		for _, file := range serviceConfigFiles(svc) {
			src, e := serviceConfigSource([]byte(readProjectFile(t, root, file.rel)), file.secret)
			if e != nil {
				t.Fatal(e)
			}
			addr := "127.0.0.1:6379"
			if file.production {
				addr = "CHANGE_ME:6379"
			}
			for key, want := range map[string]any{"redis.addr": addr, "redis.db": 0} {
				if got, ok := src.Get(key); !ok || got != want {
					t.Errorf("%s: %s=%v, want %v", file.rel, key, got, want)
				}
			}
			if svc == "relay" {
				if got, _ := src.Get("shutdown.total_timeout"); got != "26s" {
					t.Errorf("%s: shutdown.total_timeout=%v want 26s (7 Mods x 3s + 5s)", file.rel, got)
				}
			}
		}
	}
	for rel, want := range map[string]string{"deploy/dev/docker-compose.yaml": "image: redis:7.4-alpine", "deploy/k8s/base/relay.yaml": "terminationGracePeriodSeconds: 31", "deploy/shell/install.sh": "relay) STOP_TIMEOUT=31s", "deploy/dev/run.sh": "relay:9102:31"} {
		if !strings.Contains(readProjectFile(t, root, rel), want) {
			t.Errorf("%s lacks %q", rel, want)
		}
	}
	block := composeServiceBlock(readProjectFile(t, root, "deploy/docker/docker-compose.prod.yaml"), "relay")
	for _, want := range []string{"stop_grace_period: 31s", "/config.relay.yaml", "target: /etc/roost/config.yaml"} {
		if !strings.Contains(block, want) {
			t.Errorf("production Relay service lacks %q", want)
		}
	}
}
