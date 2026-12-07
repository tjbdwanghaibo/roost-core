package etcd

import (
	"context"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/viper"
)

// 单实例锁的 etcd 后端在连 etcd 之前就拒绝的配置（不需要 etcd）。

// 启用单实例锁的服务必须显式配置 etcd：opener 不沿用 etcd Mod 声明的 localhost:2379 缺省。
func TestSingletonStoreRequiresExplicitEtcdEndpoints(t *testing.T) {
	cfg := viper.New()
	cfg.Set("singleton.enabled", true)
	cfg.Set("singleton.key_prefix", "/planet/singleton")
	if _, err := SingletonStore(cfg); err == nil || !strings.Contains(err.Error(), "etcd.endpoints") {
		t.Fatalf("SingletonStore without etcd.endpoints = %v, want a refusal naming etcd.endpoints", err)
	}
}

// 地址与凭据走 etcd Mod 的同一条 `_env` 规则：声明了变量而变量为空，点名键与变量；用户名与口令要同时有。
func TestSingletonStoreReadsEtcdConnectionLikeTheEtcdMod(t *testing.T) {
	t.Setenv("ROOST_TEST_ETCD_EMPTY", "")
	cfg := viper.New()
	cfg.Set("etcd.endpoints_env", "ROOST_TEST_ETCD_EMPTY")
	if _, err := SingletonStore(cfg); err == nil || !strings.Contains(err.Error(), "etcd.endpoints_env") || !strings.Contains(err.Error(), "ROOST_TEST_ETCD_EMPTY") {
		t.Fatalf("SingletonStore with an empty endpoints variable = %v, want a refusal naming etcd.endpoints_env and the variable", err)
	}
	cfg = viper.New()
	cfg.Set("etcd.endpoints", []string{"127.0.0.1:1"})
	cfg.Set("etcd.username", "root")
	if _, err := SingletonStore(cfg); err == nil || !strings.Contains(err.Error(), "must be set together") {
		t.Fatalf("SingletonStore with a username but no password = %v, want the together refusal", err)
	}
}

// etcd 租约以整秒计：singleton.ttl 不是整秒时打开就拒绝，CompareAndSet 收到这样的 ttl 也拒绝，不偷偷取整。
func TestSingletonStoreRefusesATTLThatIsNotWholeSeconds(t *testing.T) {
	cfg := viper.New()
	cfg.Set("etcd.endpoints", []string{"127.0.0.1:1"})
	cfg.Set("singleton.enabled", true)
	cfg.Set("singleton.key_prefix", "/planet/singleton")
	cfg.Set("singleton.ttl", "1500ms")
	if _, err := SingletonStore(cfg); err == nil || !strings.Contains(err.Error(), "singleton.ttl") || !strings.Contains(err.Error(), "whole number of seconds") {
		t.Fatalf("SingletonStore with singleton.ttl 1500ms = %v, want a refusal naming singleton.ttl", err)
	}

	s, err := newSingletonStore([]string{"127.0.0.1:1"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, ttl := range []time.Duration{1500 * time.Millisecond, -time.Second} {
		if _, _, err := s.CompareAndSet(context.Background(), "/planet/singleton:game:1", nil, []byte("v"), ttl); err == nil || !strings.Contains(err.Error(), "whole number of seconds") {
			t.Fatalf("CompareAndSet with ttl %v = %v, want a refusal", ttl, err)
		}
	}
}

// Close 幂等：App 的收尾与 bootstrap 自己的清理可能各关一次，第二次不能报错（clientv3.Client.Close 本身不幂等）。
// 不需要 etcd：客户端建立时不拨号。
func TestSingletonStoreCloseIsIdempotent(t *testing.T) {
	s, err := newSingletonStore([]string{"127.0.0.1:1"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if s.lock == s.live {
		t.Fatal("the lock and Live share one client: a burst of Live queries could starve the renewal")
	}
	for attempt := 1; attempt <= 3; attempt++ {
		if err := s.Close(); err != nil {
			t.Fatalf("Close #%d = %v, want nil", attempt, err)
		}
	}
}

// 后端不可达期间锁客户端要保持约每秒重拨一次：续期只有在“后端恢复、且下一次重拨到点”之后才续得上，
// 重拨间隔越长，恢复之后白等的时间越长，短暂的中断也会拖到有效期用完而丢锁。gRPC 缺省的退避是 1s 起、
// 每次乘 1.6，第四次重拨就排到 4s 之后。
//
// 不需要 etcd：对端接受连接后立刻关闭，客户端每次拨号都失败，数 6s 内的拨号次数。
// 约每秒一次时至少 7 次（0.25s 起，1s 封顶，抖动两成）；缺省退避最多 4 次。
func TestSingletonStoreKeepsRedialingAboutOnceASecondWhileTheBackendIsDown(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	var dials atomic.Int64
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			dials.Add(1)
			_ = conn.Close()
		}
	}()

	s, err := newSingletonStore([]string{listener.Addr().String()}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	const window = 6 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), window)
	defer cancel()
	// 这次写会一直等连接，直到窗口结束：和续期一样，有调用在等时通道才会在退避到点后重拨。
	if _, _, err := s.CompareAndSet(ctx, "/planet/singleton:game:1", nil, []byte("v"), 15*time.Second); err == nil {
		t.Fatal("CompareAndSet against a backend that closes every connection succeeded")
	}
	got := dials.Load()
	t.Logf("dials in %v: %d", window, got)
	if got < 6 {
		t.Fatalf("the lock client dialed %d times in %v while the backend was down, want at least 6 (about one per second)", got, window)
	}
}
