//go:build relayloadinterop && unix

package relayloadinterop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/viper"
	"github.com/tjbdwanghaibo/roost-core/framework/app"
	kitetcd "github.com/tjbdwanghaibo/roost-core/wiring/etcd"
	kitnats "github.com/tjbdwanghaibo/roost-core/wiring/nats"
	kitredis "github.com/tjbdwanghaibo/roost-core/wiring/redis"
	kitrelay "github.com/tjbdwanghaibo/roost-core/wiring/relay"
)

const (
	prefix     = "/loopback/relays/"
	subject    = "loopback.lobby"
	fixtureKey = "LOOPBACK_RELAY_KEY"
	childEnv   = "ROOST_RELAYLOAD_INTEROP_CHILD"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func await(t *testing.T, name string, check func() error) {
	t.Helper()
	var err error
	for until := time.Now().Add(12 * time.Second); time.Now().Before(until); time.Sleep(50 * time.Millisecond) {
		if err = check(); err == nil {
			return
		}
	}
	t.Fatalf("%s: %v", name, err)
}

func freeAddress(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	must(t, err)
	addr := l.Addr().String()
	must(t, l.Close())
	return addr
}

// 只管理本测试创建的进程句柄，不扫描端口找 PID，不使用环境中已有的服务。
type process struct {
	cmd  *exec.Cmd
	in   io.WriteCloser
	done chan struct{}
	err  error // 只在 done 关闭后读取。
}

func launch(t *testing.T, cmd *exec.Cmd) *process {
	t.Helper()
	cmd.Dir = t.TempDir()
	logPath := filepath.Join(cmd.Dir, "process.log")
	log, err := os.Create(logPath)
	must(t, err)
	defer log.Close()
	cmd.Stdout, cmd.Stderr = log, log
	in, err := cmd.StdinPipe()
	must(t, err)
	must(t, cmd.Start())
	p := &process{cmd: cmd, in: in, done: make(chan struct{})}
	go func() { p.err = cmd.Wait(); close(p.done) }()
	t.Cleanup(func() {
		p.kill(t)
		if t.Failed() {
			b, _ := os.ReadFile(logPath)
			if len(b) > 4096 {
				b = b[len(b)-4096:]
			}
			t.Logf("%s tail:\n%s", filepath.Base(cmd.Path), b)
		}
	})
	return p
}
func (p *process) kill(t *testing.T) {
	t.Helper()
	select {
	case <-p.done:
		return
	default:
	}
	_ = p.cmd.Process.Kill()
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		t.Errorf("child %d did not exit", p.cmd.Process.Pid)
	}
}

// 注入崩溃的用例必须看到自己发出的 SIGKILL，而不是碰巧观察到已死进程。
func (p *process) crash(t *testing.T) {
	t.Helper()
	must(t, p.cmd.Process.Kill())
	select {
	case <-p.done:
		var exit *exec.ExitError
		if !errors.As(p.err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Fatalf("unexpected child exit: %v", p.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("child did not acknowledge SIGKILL")
	}
}
func (p *process) graceful(t *testing.T) {
	t.Helper()
	must(t, p.in.Close())
	select {
	case <-p.done:
		must(t, p.err)
	case <-time.After(12 * time.Second):
		t.Fatal("relay graceful exit timed out")
	}
}

// TCP 就绪仅作启动栅栏；Mod.Start 随后检查各依赖协议，不能把 listen 当作读写成功。
func waitPort(t *testing.T, addr string, p *process) {
	t.Helper()
	await(t, "listen "+addr, func() error {
		select {
		case <-p.done:
			t.Fatalf("child exited: %v", p.err)
		default:
		}
		c, e := net.DialTimeout("tcp4", addr, 100*time.Millisecond)
		if e == nil {
			c.Close()
		}
		return e
	})
}

type cluster struct{ Redis, Etcd, NATS string }
type services struct {
	cluster
	redis, etcd *process
}

func dependencies(t *testing.T) services {
	t.Helper()
	for _, exe := range []string{"redis-server", "redis-cli", "etcd", "nats-server"} {
		_, err := exec.LookPath(exe)
		must(t, err)
	}
	r := freeAddress(t)
	_, rport, _ := net.SplitHostPort(r)
	rp := launch(t, exec.Command("redis-server", "--bind", "127.0.0.1", "--port", rport, "--save", "", "--appendonly", "no", "--daemonize", "no"))
	waitPort(t, r, rp)
	// 分配空闲端口和子进程 bind 之间存在窗口；变更 ACL 前以 Redis 自报的 PID 确认所有权。
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	info, err := exec.CommandContext(ctx, "redis-cli", "-h", "127.0.0.1", "-p", rport, "--raw", "INFO", "server").Output()
	must(t, err)
	if !strings.Contains(strings.ReplaceAll(string(info), "\r\n", "\n"), fmt.Sprintf("\nprocess_id:%d\n", rp.cmd.Process.Pid)) {
		t.Fatal("Redis endpoint does not belong to this fixture")
	}
	n := freeAddress(t)
	_, nport, _ := net.SplitHostPort(n)
	np := launch(t, exec.Command("nats-server", "-a", "127.0.0.1", "-p", nport))
	waitPort(t, n, np)
	e := freeAddress(t)
	peer := freeAddress(t)
	for peer == e {
		peer = freeAddress(t)
	}
	http, peer := "http://"+e, "http://"+peer
	ep := launch(t, exec.Command("etcd", "--name", "loopback", "--data-dir", "data", "--listen-client-urls", http, "--advertise-client-urls", http, "--listen-peer-urls", peer, "--initial-advertise-peer-urls", peer, "--initial-cluster", "loopback="+peer, "--log-level", "error"))
	waitPort(t, e, ep)
	return services{cluster{r, e, "nats://" + n}, rp, ep}
}

// 只改变专用 Redis 中相应 Relay 的写脚本权限，不停目录、监听、心跳、Lobby 的房间库或读端。
func (s services) sampling(t *testing.T, user string, on bool) {
	t.Helper()
	_, port, _ := net.SplitHostPort(s.Redis)
	args := []string{"-h", "127.0.0.1", "-p", port, "--raw", "ACL", "SETUSER", user, "on", ">loopback-test-only", "~*", "+@all"}
	if !on {
		args = append(args, "-eval", "-evalsha")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "redis-cli", args...).CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "OK" {
		t.Fatalf("Redis fixture ACL: %s (%v)", out, err)
	}
}

func (c cluster) config(typ string, sid int) *viper.Viper {
	v := viper.New()
	v.Set("sid", sid)
	v.Set("server_type", typ)
	v.Set("redis.addr", c.Redis)
	v.Set("nats.url", c.NATS)
	v.Set("nats.prefix", "loopback")
	v.Set("etcd.endpoints", []string{c.Etcd})
	return v
}

func registry(t *testing.T, cfg *viper.Viper, service app.Mod) *app.Registry {
	t.Helper()
	r := app.NewRegistry(cfg)
	for _, m := range []app.Mod{kitredis.NewRedisMod(), kitetcd.NewEtcdMod(), kitnats.NewNatsMod(nil), service} {
		must(t, m.Init(cfg))
		must(t, m.Provide(r))
		t.Cleanup(m.Stop)
		must(t, m.Start())
	}
	return r
}
func serve(t *testing.T, r *app.Registry, s app.Service) {
	t.Helper()
	must(t, s.Init(r))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		end, stop := context.WithTimeout(context.Background(), 6*time.Second)
		defer stop()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-end.Done():
			t.Error("Serve did not finish")
		}
		if err := s.Shutdown(end); err != nil {
			t.Error(err)
		}
	})
}

type relayInstance struct {
	cluster
	Name, Address string
	SID           int
}

func (s services) relay(t *testing.T, name string, sid int) (*process, string) {
	t.Helper()
	addr := freeAddress(t)
	exe, e := os.Executable()
	must(t, e)
	cmd := exec.Command(exe, "-test.run=^TestLeaseScopedRelayLoad$", "-test.v")
	cmd.Env = append(os.Environ(), childEnv+"=1")
	p := launch(t, cmd)
	must(t, json.NewEncoder(p.in).Encode(relayInstance{s.cluster, name, addr, sid}))
	waitPort(t, addr, p)
	return p, addr
}

// 子进程只因 stdin EOF 正常退出。直接 Kill 绕过所有 Cleanup，检验租约和样本自然到期。
func relayProcess(t *testing.T) {
	var v relayInstance
	must(t, json.NewDecoder(os.Stdin).Decode(&v))
	cfg := v.config("relay", v.SID)
	cfg.Set("redis.username", v.Name)
	cfg.Set("redis.password", "loopback-test-only")
	cfg.Set("relay.instance", v.Name)
	cfg.Set("relay.listen", v.Address)
	cfg.Set("relay.advertise_addr", v.Address)
	cfg.Set("relay.registry_prefix", prefix)
	cfg.Set("relay.registry_ttl", "3s")
	cfg.Set("relay.subject", subject)
	cfg.Set("relay.token_key_env", fixtureKey)
	cfg.Set("relay.host_idle_timeout", "2m")
	cfg.Set("relay.idle_timeout", "2m")
	r := registry(t, cfg, kitrelay.NewMod())
	serve(t, r, kitrelay.NewServer())
	_, err := io.Copy(io.Discard, os.Stdin)
	must(t, err)
}

func checkPort(t *testing.T, addr string) {
	t.Helper()
	conn, e := net.DialTimeout("tcp4", addr, time.Second)
	if e != nil {
		t.Fatalf("advertised endpoint %s: %v", addr, e)
	}
	conn.Close()
}
