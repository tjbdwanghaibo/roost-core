//go:build integration

package account

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"slices"
	"strconv"
	"testing"
	"time"

	fetcd "github.com/tjbdwanghaibo/roost-core/infra/network/etcd"
	etcdDriver "github.com/tjbdwanghaibo/roost-core/infra/network/etcd/driver"
	fredis "github.com/tjbdwanghaibo/roost-core/infra/storage/redis"
	redisDriver "github.com/tjbdwanghaibo/roost-core/infra/storage/redis/driver"
)

// 两个进程均为本用例专属，不读测试机已有集群；限制 etcd 配额、禁止 Redis 持久化。
func splitTestDatabases(t *testing.T) (*etcdDriver.Client, *redisDriver.Client) {
	t.Helper()
	addr := func() string {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		return l.Addr().String()
	}
	run := func(name string, args ...string) {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Skipf("%s not installed", name)
		}
		cmd := exec.Command(path, args...)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	}
	client := addr()
	peer := addr()
	for peer == client {
		peer = addr()
	}
	cu, pu := "http://"+client, "http://"+peer
	run("etcd", "--name", "presence", "--data-dir", t.TempDir(), "--listen-client-urls", cu, "--advertise-client-urls", cu, "--listen-peer-urls", pu, "--initial-advertise-peer-urls", pu, "--initial-cluster", "presence="+pu, "--quota-backend-bytes", "16777216", "--max-wals", "1", "--max-snapshots", "1", "--log-level", "error")
	raddr := addr()
	for raddr == peer || raddr == client {
		raddr = addr()
	}
	_, port, err := net.SplitHostPort(raddr)
	if err != nil {
		t.Fatal(err)
	}
	run("redis-server", "--bind", "127.0.0.1", "--port", port, "--save", "", "--appendonly", "no", "--maxmemory", "16mb", "--dir", t.TempDir())
	ec, err := etcdDriver.NewClient(&fetcd.Config{Endpoints: []string{cu}, DialTimeout: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ec.Close() })
	r := redisDriver.NewRedisClient(&fredis.Config{Addr: raddr, DialTimeout: time.Second, ReadTimeout: time.Second, WriteTimeout: time.Second})
	t.Cleanup(func() { _ = r.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := ec.GetWithPrefix(ctx, "/health/"); err != nil {
		t.Fatalf("isolated etcd startup: %v", err)
	}
	if err := r.Raw().Ping(ctx).Err(); err != nil {
		t.Fatalf("isolated Redis startup: %v", err)
	}
	return ec, r
}

type splitInterceptTxn struct {
	fetcd.IEtcd
	before func(fetcd.Cmp, []fetcd.Op)
}

func (i splitInterceptTxn) Txn(ctx context.Context, c fetcd.Cmp, yes, no []fetcd.Op) (*fetcd.TxnResponse, error) {
	i.before(c, yes)
	return i.IEtcd.Txn(ctx, c, yes, no)
}

func TestSplitPresenceRealDatabases(t *testing.T) {
	ec, r := splitTestDatabases(t)
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	service := func(t *testing.T, ec fetcd.IEtcd, r fredis.ScriptRunner, prefix string) *Service {
		t.Helper()
		s, err := NewSplitPresenceStore(ec, r, prefix, prefix)
		if err != nil {
			t.Fatal(err)
		}
		return &Service{presence: s}
	}
	t.Run("partial-commit-ordering-and-physical-storage", func(t *testing.T) {
		const prefix = "/sample"
		const ttl = 10
		s := service(t, ec, r, prefix)
		p := ServerPresence{ServerID: 7, Addr: "public:8000", WSAddr: "wss://play/ws", Tags: []string{"hot"}, Owner: presenceOwnerA, LoadKnown: true, Load: 4, SampledAtUnixMilli: 123}
		read := func(wantOwner, wantAddr string, wants int, known bool) ServerPresence {
			t.Helper()
			l, e := s.ListServerPresence(ctx)
			if e != nil || len(l) != 1 {
				t.Fatalf("list=%+v %v", l, e)
			}
			v := l[0]
			if v.Owner != wantOwner || v.Addr != wantAddr || v.Load != wants || v.LoadKnown != known || (v.SampledAtUnixMilli > 0) != known || v.SampledAtUnixMilli == 123 {
				t.Fatalf("wrong joined sample: %+v", v)
			}
			return v
		}
		if e := s.ReportServerPresence(ctx, p, ttl); e != nil {
			t.Fatal(e)
		}
		v := read(p.Owner, p.Addr, 4, true)
		kv, e := ec.Get(ctx, prefix+"/7")
		var ep map[string]any
		if e != nil || kv.Lease == 0 || json.Unmarshal([]byte(kv.Value), &ep) != nil || len(ep) != 4 || ep["addr"] != p.Addr || ep["owner"] != p.Owner || ep["ws_addr"] != p.WSAddr || ep["tags"] == nil {
			t.Fatalf("etcd endpoint has unrelated fields or lacks lease: %+v %v", kv, e)
		}
		keys, e := r.Raw().Keys(ctx, prefix+":*").Result()
		if e != nil || len(keys) != 1 {
			t.Fatalf("sample keys: %v %v", keys, e)
		}
		sample, e := r.Raw().HGetAll(ctx, keys[0]).Result()
		if e != nil || len(sample) != 6 || sample["server_id"] != "7" || sample["owner"] != p.Owner || sample["load"] != "4" || sample["load_known"] != "1" || sample["sample_id"] != sampleRevision(kv.ModRevision) || sample["sampled_at_unix_ms"] != strconv.FormatInt(v.SampledAtUnixMilli, 10) {
			t.Fatalf("Redis sample schema/time: %+v %v", sample, e)
		}
		left, e := r.Raw().PTTL(ctx, keys[0]).Result()
		if e != nil || left <= 0 || left > ttl*time.Second {
			t.Fatalf("sample TTL: %v, %v", left, e)
		}
		b := p
		b.Owner = presenceOwnerB
		if err := s.ReportServerPresence(ctx, b, ttl); !errors.Is(err, ErrRangeInvalid) {
			t.Fatalf("other owner stole endpoint: %v", err)
		}
		if err := s.WithdrawOwnedServerPresence(ctx, 7, b.Owner); !errors.Is(err, ErrRangeInvalid) {
			t.Fatal(err)
		}
		// 旧心跳已提交端点，但在 Redis 写前暂停，新心跳能独立提交且旧写不能压过它。
		var deliverLate func() (any, error)
		slow := service(t, ec, splitTestEval(func(_ context.Context, lua string, k []string, args ...any) (any, error) {
			deliverLate = func() (any, error) { return r.Eval(ctx, lua, k, args...) }
			return nil, context.DeadlineExceeded // 客户端超时并不等于命令不再执行。
		}), prefix)
		first := p
		first.Addr = "first:1000"
		first.Load = 88
		if err := slow.ReportServerPresence(ctx, first, ttl); !errors.Is(err, context.DeadlineExceeded) || deliverLate == nil {
			t.Fatalf("missing ambiguous Redis result: %v", err)
		}
		read(p.Owner, first.Addr, 0, false)
		p.Addr = "next:1001"
		p.Load = 0
		if e := s.ReportServerPresence(ctx, p, ttl); e != nil {
			t.Fatal(e)
		}
		if n, e := deliverLate(); e != nil || n != int64(0) {
			t.Fatalf("late sample was not rejected: %v %v", n, e)
		}
		read(p.Owner, p.Addr, 0, true)
		// 错误的样本 token 既不刷新 TTL 也不影响端点。地址提交成功但样本写入错误时必须明确报错。
		fail := errors.New("Redis write unavailable")
		broken := service(t, ec, splitTestEval(func(context.Context, string, []string, ...any) (any, error) { return nil, fail }), prefix)
		p.Addr = "survives:1002"
		if e := broken.ReportServerPresence(ctx, p, ttl); !errors.Is(e, fail) {
			t.Fatalf("missing partial commit error: %v", e)
		}
		v = read(p.Owner, p.Addr, 0, false)
		if v.WSAddr != p.WSAddr || !slices.Equal(v.Tags, p.Tags) {
			t.Fatalf("lost endpoints/tags: %+v", v)
		}
		// 让旧 Stop 停在读、删之间；先续报、再正常撤离和重新占有，旧事务即使恢复也不能删接班人。
		lag := service(t, splitInterceptTxn{IEtcd: ec, before: func(_ fetcd.Cmp, _ []fetcd.Op) {
			if e := s.ReportServerPresence(ctx, p, ttl); e != nil {
				t.Fatal(e)
			}
			if e := s.WithdrawOwnedServerPresence(ctx, 7, p.Owner); e != nil {
				t.Fatal(e)
			}
			if e := s.ReportServerPresence(ctx, b, ttl); e != nil {
				t.Fatal(e)
			}
		}}, r, prefix)
		if e := lag.WithdrawOwnedServerPresence(ctx, 7, presenceOwnerA); !errors.Is(e, ErrRangeInvalid) {
			t.Fatalf("stale withdrawal: %v", e)
		}
		read(b.Owner, b.Addr, b.Load, true)
		if e := r.Raw().Del(ctx, keys[0]).Err(); e != nil {
			t.Fatal(e)
		}
		read(b.Owner, b.Addr, 0, false)
		// 旧续报也可能在读 Owner 后卡住，不能在接班人的租约上重写端点或写 Redis。
		lag = service(t, splitInterceptTxn{IEtcd: ec, before: func(_ fetcd.Cmp, _ []fetcd.Op) {
			if e := s.WithdrawOwnedServerPresence(ctx, 7, b.Owner); e != nil {
				t.Fatal(e)
			}
			if e := s.ReportServerPresence(ctx, p, ttl); e != nil {
				t.Fatal(e)
			}
		}}, r, prefix)
		if e := lag.ReportServerPresence(ctx, b, ttl); !errors.Is(e, ErrRangeInvalid) {
			t.Fatalf("stale renewal: %v", e)
		}
		read(p.Owner, p.Addr, p.Load, true)
	})
	t.Run("owner-claim-and-lease-expiry", func(t *testing.T) {
		s := service(t, ec, r, "/race")
		start := make(chan struct{})
		done := make(chan error, 2)
		for _, owner := range []string{presenceOwnerA, presenceOwnerB} {
			go func() {
				<-start
				done <- s.ReportServerPresence(ctx, ServerPresence{ServerID: 42, Owner: owner, Addr: "h:42", LoadKnown: true}, 1)
			}()
		}
		close(start)
		e1, e2 := <-done, <-done
		if (e1 == nil) == (e2 == nil) || e1 != nil && !errors.Is(e1, ErrRangeInvalid) || e2 != nil && !errors.Is(e2, ErrRangeInvalid) {
			t.Fatalf("two first owners: %v %v", e1, e2)
		}
		deadline := time.Now().Add(8 * time.Second)
		for {
			list, e := s.ListServerPresence(ctx)
			if e != nil {
				t.Fatal(e)
			}
			if len(list) == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("expired etcd endpoint remains live")
			}
			time.Sleep(40 * time.Millisecond)
		}
		keys, e := r.Raw().Keys(ctx, "/race:*").Result()
		if e != nil || len(keys) != 0 {
			t.Fatalf("sample did not expire independently: %v %v", keys, e)
		}
		if e := s.ReportServerPresence(ctx, ServerPresence{ServerID: 42, Owner: presenceOwnerB, Addr: "new:42"}, 1); e != nil {
			t.Fatal(e)
		}
	})
	t.Run("legacy-Redis-owned-withdrawal", func(t *testing.T) {
		old, e := NewRedisPresenceStore(r, "old:presence")
		if e != nil {
			t.Fatal(e)
		}
		s := &Service{presence: old}
		p := ServerPresence{ServerID: 1, Addr: "h:1", Owner: presenceOwnerA}
		if e = s.ReportServerPresence(ctx, p, 10); e != nil {
			t.Fatal(e)
		}
		if e = s.WithdrawOwnedServerPresence(ctx, 1, presenceOwnerB); !errors.Is(e, ErrRangeInvalid) {
			t.Fatal(e)
		}
		if l, e := s.ListServerPresence(ctx); e != nil || len(l) != 1 {
			t.Fatalf("lost old record: %v %v", l, e)
		}
		if e = s.WithdrawOwnedServerPresence(ctx, 1, presenceOwnerA); e != nil {
			t.Fatal(e)
		}
		if l, e := s.ListServerPresence(ctx); e != nil || len(l) != 0 {
			t.Fatalf("record remained: %v %v", l, e)
		}
	})
	t.Run("bounded-concurrent-admissions", func(t *testing.T) {
		const prefix = "/cap"
		s := service(t, ec, r, prefix)
		lease, e := ec.Grant(ctx, 45)
		if e != nil {
			t.Fatal(e)
		}
		body := `{"owner":"` + presenceOwnerA + `","addr":"h:55"}`
		for lo := 1; lo < MaxServers; lo += 64 {
			var ops []fetcd.Op
			for id := lo; id < min(MaxServers, lo+64); id++ {
				ops = append(ops, fetcd.Op{Type: fetcd.OpPut, Key: fmt.Sprintf("%s/%d", prefix, id), Value: body, Lease: lease})
			}
			res, e := ec.Txn(ctx, fetcd.Cmp{Key: prefix + "/_fixture", Target: fetcd.CmpVersion, Op: fetcd.CmpEqual, Value: int64(0)}, ops, nil)
			if e != nil || !res.Succeeded {
				t.Fatalf("seed: %v %v", res, e)
			}
		}
		start := make(chan struct{})
		done := make(chan error, 8)
		for i := range 8 {
			go func() {
				<-start
				done <- s.ReportServerPresence(ctx, ServerPresence{ServerID: int32(MaxServers + i), Owner: presenceOwnerB, Addr: "h:55"}, 15)
			}()
		}
		close(start)
		added := 0
		for range 8 {
			if err := <-done; err == nil {
				added++
			} else if !errors.Is(err, ErrRangeInvalid) {
				t.Fatal(err)
			}
		}
		if added != 1 {
			t.Fatalf("admitted %d with only one SID available", added)
		}
		if err := s.ReportServerPresence(ctx, ServerPresence{ServerID: 1, Owner: presenceOwnerA, Addr: "renew:55"}, 15); err != nil {
			t.Fatalf("full table denied renewal: %v", err)
		}
		if err := s.WithdrawOwnedServerPresence(ctx, 1, presenceOwnerA); err != nil {
			t.Fatal(err)
		}
		if err := s.ReportServerPresence(ctx, ServerPresence{ServerID: 9999, Owner: presenceOwnerB, Addr: "replacement:55"}, 15); err != nil {
			t.Fatalf("withdrawal failed to release capacity: %v", err)
		}
	})
}
