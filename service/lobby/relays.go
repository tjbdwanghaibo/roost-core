package lobby

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	fetcd "github.com/tjbdwanghaibo/roost-core/infra/network/etcd"
	"github.com/tjbdwanghaibo/roost-core/service/relayload"
)

// Relay 是一个 relay 实例在 etcd 里的广播，也是房间记录里“这个房间在哪个 relay 上”的那一份。
//
// etcd 契约（relay 写、lobby 读）：
//
//	键：<lobby.relay_registry_prefix><instance>        例如 /party/relays/relay-1
//	值：JSON {"instance":"relay-1","tcp_addr":"10.0.0.5:7100","ws_addr":"wss://relay1.example.com/relay"}
//
// 约定：
//   - 键挂在 relay 进程的租约上：进程没了，键随租约过期消失，lobby 不再把新房间分给它；
//   - instance 等于键的最后一段，也是 relay 令牌里的实例名（relay 只认写着自己名字的令牌）与命令主题的最后一段，
//     只许字母数字、下划线、连字符，1～64 个字符；
//   - tcp_addr 是 host:port，ws_addr 是完整的 ws:// 或 wss:// URL（含路径）；没有开某种接入就不写那个字段；
//   - short_header 为 true 且带 boot_id 表示本进程显式提供普通房短头协商；缺省不支持，和 DL1 及验权独立；
//   - frame_policies 为该进程实际启用的 FC1 策略名 → {hz,digest}；没有 boot_id 或不完整的条目不能用于帧房；
//   - 房间数只从 Redis 按实例与本次 etcd 租约读取；旧广告的 rooms 即使存在也忽略。
type Relay struct {
	// 非空表示该进程实现托管房的绝对期限、入席 fence 和有回执的关房命令。
	ManagedBoot      string   `json:"managed_boot,omitempty"`
	ShortHeader      bool     `json:"short_header,omitempty"`
	Instance         string   `json:"instance"`
	TCPAddr          string   `json:"tcp_addr,omitempty"`
	WSAddr           string   `json:"ws_addr,omitempty"`
	Rooms            int      `json:"-"` // 只供本次排名；缺样本不等于零房间。
	RoomsKnown       bool     `json:"-"`
	BootID           string   `json:"boot_id,omitempty"`
	DeliveryProfiles []string `json:"delivery_profiles,omitempty"`
	// 名称 → Relay 实际启用的有序消息规则表的 SHA-256（64 个小写十六进制字符）。
	DeliveryPolicies map[string]string        `json:"delivery_policies,omitempty"`
	FramePolicies    map[string]FramePolicyAd `json:"frame_policies,omitempty"`
	// 只有验证过 lane 互斥、支持联合握手的进程才广播：帧策略名 → 兼容的 DL1 session 策略名。
	FrameSessionPairs map[string][]string `json:"frame_session_pairs,omitempty"`
}

// Addr 是这个实例给 transport 的地址；没有时为空。
func (r Relay) Addr(transport Transport) string {
	if transport == TransportWS {
		return r.WSAddr
	}
	return r.TCPAddr
}

// 普通房不换路由，也不事后升级存量房。可选提示的复核失败只退回原帧，不影响加入或席位。
func (s *Service) liveShortHeader(ctx context.Context, room Room, transport Transport) bool {
	if !room.Relay.offersShortHeader() || room.Delivery != "" {
		return false
	}
	// 发现服务不可用时，不能为一个优化提示无限期阻塞一张原本能签出的票。
	ctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	ads, err := s.relayAds(ctx)
	if err != nil {
		return false
	}
	ad, ok := room.liveRoute(ads) // 同 instance、同 boot；不能改签给另一个进程或新的接入地址。
	return ok && ad.ShortHeader && ad.Addr(transport) == room.Relay.Addr(transport)
}

func (r Relay) offersShortHeader() bool { return r.ShortHeader && r.BootID != "" }

// RelayDirectory 列出当前可用的 relay 实例。
type RelayDirectory interface {
	Relays(ctx context.Context) ([]Relay, error)
}

type loadReader interface {
	Read(ctx context.Context, refs []relayload.Ref) (map[relayload.Ref]int, error)
}

// EtcdRelays 从 etcd 前缀读取当前实例广播，不缓存可能已经过期的能力声明。
// Loads 只补充排名提示；缺失或故障不影响实例资格，也不能用于发现实例。
type EtcdRelays struct {
	Client interface {
		GetWithPrefix(ctx context.Context, prefix string) ([]*fetcd.KV, error)
	}
	Prefix string
	Loads  loadReader
}

// relaySnapshot 把一次发现读到的租约绑定在这次快照上。负载不参与现有路由的有效性判断。
type relaySnapshot struct {
	ads    []Relay
	leases map[string]int64
	loads  loadReader
}

func (s *Service) relaySnapshot(ctx context.Context) (relaySnapshot, error) {
	if directory, ok := s.cfg.Relays.(interface {
		snapshot(context.Context) (relaySnapshot, error)
	}); ok {
		return directory.snapshot(ctx)
	}
	ads, err := s.cfg.Relays.Relays(ctx)
	return relaySnapshot{ads: ads}, err
}

func (s *Service) relayAds(ctx context.Context) ([]Relay, error) {
	snap, err := s.relaySnapshot(ctx)
	return snap.ads, err
}

// Relays 列出有效广播及本次可读的排名提示；etcd 读取失败不回退到 Redis。
func (e EtcdRelays) Relays(ctx context.Context) ([]Relay, error) {
	snap, err := e.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	snap.readLoads(ctx, snap.ads)
	return snap.ads, nil
}

func (e EtcdRelays) snapshot(ctx context.Context) (relaySnapshot, error) {
	if e.Client == nil || strings.TrimSpace(e.Prefix) == "" {
		return relaySnapshot{}, fmt.Errorf("lobby: etcd relay directory needs a client and a prefix")
	}
	kvs, err := e.Client.GetWithPrefix(ctx, e.Prefix)
	if err != nil {
		return relaySnapshot{}, fmt.Errorf("lobby: read relay registry %s: %w", e.Prefix, err)
	}
	snap := relaySnapshot{ads: make([]Relay, 0, len(kvs)), leases: make(map[string]int64, len(kvs)), loads: e.Loads}
	for _, kv := range kvs {
		if kv == nil || kv.Lease == 0 {
			continue
		}
		var relay Relay
		if err := json.Unmarshal([]byte(kv.Value), &relay); err != nil || !labelPattern.MatchString(relay.Instance) ||
			kv.Key != e.Prefix+relay.Instance {
			slog.Warn("lobby: skipping unreadable relay registration", "key", kv.Key, "err", err)
			continue
		}
		if _, seen := snap.leases[relay.Instance]; seen { // 完整键唯一；同一候选不重复查 Redis。
			continue
		}
		snap.leases[relay.Instance] = kv.Lease
		snap.ads = append(snap.ads, relay)
	}
	return snap, nil
}

func (s relaySnapshot) readLoads(ctx context.Context, ads []Relay) {
	if s.loads == nil || len(ads) == 0 {
		return
	}
	refs := make([]relayload.Ref, len(ads))
	for i, ad := range ads {
		refs[i] = relayload.Ref{Instance: ad.Instance, Lease: s.leases[ad.Instance]}
	}
	// 这是可选的排序信息；不可达时不能无限等待一次正常建房。
	ctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	counts, err := s.loads.Read(ctx, refs)
	if err != nil || ctx.Err() != nil {
		return
	}
	for i, ref := range refs {
		if n, ok := counts[ref]; ok && n >= 0 {
			ads[i].Rooms, ads[i].RoomsKnown = n, true
		}
	}
}

func (r Relay) supports(profile, policy, requiredDigest string) bool {
	if profile == "" {
		return true
	}
	digest := r.DeliveryPolicies[policy]
	if r.BootID == "" || !slices.Contains(r.DeliveryProfiles, profile) || len(digest) != 64 || strings.ToLower(digest) != digest {
		return false
	}
	_, err := hex.DecodeString(digest)
	return err == nil && (requiredDigest == "" || digest == requiredDigest)
}

// pick 只为能接这间房的候选查询负载；恢复时排除已失去路由的原进程。
func (s relaySnapshot) pick(ctx context.Context, transport Transport, profile, policy, digest string, exclude *Relay) (Relay, bool) {
	var eligible []Relay
	for _, ad := range s.ads {
		if exclude != nil && ad.Instance == exclude.Instance && ad.BootID == exclude.BootID {
			continue
		}
		if ad.Addr(transport) != "" && ad.supports(profile, policy, digest) {
			eligible = append(eligible, ad)
		}
	}
	if len(eligible) == 0 {
		return Relay{}, false
	}
	if len(eligible) > 1 {
		s.readLoads(ctx, eligible)
	}
	best := eligible[0]
	for _, ad := range eligible[1:] {
		if ad.lessLoadedThan(best) {
			best = ad
		}
	}
	return best, true
}

func (r Relay) lessLoadedThan(other Relay) bool {
	known, otherKnown := r.RoomsKnown && r.Rooms >= 0, other.RoomsKnown && other.Rooms >= 0
	if known != otherKnown {
		return known
	}
	if known && r.Rooms != other.Rooms {
		return r.Rooms < other.Rooms
	}
	return r.Instance < other.Instance
}

// roomRoute 只保留路由，即使 RoomStore 不经 JSON（如内存目录）也不把排名样本固化在房间里。
func (r Relay) roomRoute() Relay {
	r.Rooms, r.RoomsKnown = 0, false
	// 只在 Room 顶层冻结所选 FC1 策略，不把整台 Relay 的帧表写到每个房间。
	r.FramePolicies = nil
	r.FrameSessionPairs = nil
	return r
}
