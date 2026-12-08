package account

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	fetcd "github.com/tjbdwanghaibo/roost-core/infra/network/etcd"
	fredis "github.com/tjbdwanghaibo/roost-core/infra/storage/redis"
)

// NewSplitPresenceStore 只把端点事实交给 etcd，Redis 只收有 TTL 的人数样本。两个前缀都是此表专用的命名空间，
// 不从旧 Redis 心跳或进程发现目录补数据。调用方拥有连接，本实现不在后台偷偷续租。
func NewSplitPresenceStore(ec fetcd.IEtcd, redis fredis.ScriptRunner, etcdPrefix, redisPrefix string) (PresenceStore, error) {
	etcdPrefix = strings.TrimRight(strings.TrimSpace(etcdPrefix), "/")
	redisPrefix = strings.TrimSpace(redisPrefix)
	if ec == nil || redis == nil || etcdPrefix == "" || redisPrefix == "" {
		return nil, errors.New("account: split presence requires etcd, Redis and two dedicated prefixes")
	}
	return &splitPresenceStore{ec: ec, redis: redis, prefix: etcdPrefix + "/", loads: redisPrefix + ":{presence-load}:"}, nil
}

type splitPresenceStore struct {
	ec            fetcd.IEtcd
	redis         fredis.ScriptRunner
	prefix, loads string
}

// sid 在键上，心跳标识直接取 etcd ModRevision，不复制到端点值；尤其不在 etcd 存人数或采样时间。
type leasedEndpoint struct {
	Addr   string   `json:"addr"`
	WSAddr string   `json:"ws_addr,omitempty"`
	Tags   []string `json:"tags,omitempty"`
	Owner  string   `json:"owner"`
}

func validPresenceOwner(owner string) bool {
	if len(owner) != 32 {
		return false
	}
	for _, c := range owner {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func presenceOwnerConflict(sid int32) error {
	return fmt.Errorf("%w: server %d presence belongs to a different owner or has changed", ErrRangeInvalid, sid)
}

func (s *splitPresenceStore) sid(key string) (int32, bool) {
	name, ok := strings.CutPrefix(key, s.prefix)
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(name, 10, 32)
	return int32(n), err == nil && n > 0 && strconv.FormatInt(n, 10) == name
}

func (s *splitPresenceStore) endpoint(kv *fetcd.KV, sid int32) (ServerPresence, bool) {
	var ep leasedEndpoint
	if kv.Lease == 0 || kv.ModRevision <= 0 || json.Unmarshal([]byte(kv.Value), &ep) != nil || !validPresenceOwner(ep.Owner) {
		return ServerPresence{}, false
	}
	p, err := (ServerPresence{ServerID: sid, Addr: ep.Addr, WSAddr: ep.WSAddr, Tags: ep.Tags, Owner: ep.Owner}).validate()
	return p, err == nil
}

func (s *splitPresenceStore) get(ctx context.Context, key string) (*fetcd.KV, error) {
	kv, err := s.ec.Get(ctx, key)
	if errors.Is(err, fetcd.ErrKeyNotFound) {
		return nil, nil
	}
	return kv, err
}

// compare 使用单键的 ModRevision；正数匹配特定一次提交（即使值相同），0 只匹配缺席。
func (s *splitPresenceStore) compare(ctx context.Context, key string, rev int64, ops ...fetcd.Op) (*fetcd.TxnResponse, error) {
	r, err := s.ec.Txn(ctx, fetcd.Cmp{Key: key, Target: fetcd.CmpModRevision, Op: fetcd.CmpEqual, Value: rev}, ops, nil)
	if err == nil && (r == nil || r.Succeeded && r.Revision <= 0) {
		return nil, errPresenceStoreBroken
	}
	return r, err
}

// 新 SID 才走表级准入：所有“缺席 → 存在”与同一个空值标记的改版原子提交。读取正的标记版本，再数 SID，
// 最后比较该版本；中途的删除/到期只会释放名额，新增一定改版。标记也带租约，消失时必须先单独建标记再计数，
// 不能拿两次“没有标记”当同一个版本。既有 SID 的心跳与离开只需比较本条，互不串行。
func (s *splitPresenceStore) admit(ctx context.Context, sid int32, put fetcd.Op) (*fetcd.TxnResponse, error) {
	gate := s.prefix + "_admission"
	bump := fetcd.Op{Type: fetcd.OpPut, Key: gate, Lease: put.Lease}
	for {
		g, err := s.get(ctx, gate)
		if err != nil {
			return nil, err
		}
		var rev int64
		if g == nil {
			r, e := s.compare(ctx, gate, 0, bump)
			if e != nil {
				return nil, e
			}
			if !r.Succeeded {
				continue
			}
			rev = r.Revision
		} else {
			rev = g.ModRevision
			if rev <= 0 {
				return nil, errPresenceStoreBroken
			}
		}
		rows, err := s.ec.GetWithPrefix(ctx, s.prefix)
		if err != nil {
			return nil, err
		}
		count := 0
		for _, kv := range rows {
			if kv == nil {
				continue
			}
			if id, ok := s.sid(kv.Key); ok {
				if id == sid {
					return nil, presenceOwnerConflict(sid)
				}
				count++
			}
		}
		if count >= MaxServers {
			return nil, fmt.Errorf("%w: presence limit %d reached", ErrRangeInvalid, MaxServers)
		}
		r, err := s.compare(ctx, gate, rev, bump, put)
		if err != nil {
			return nil, err
		}
		if r.Succeeded {
			return r, nil
		}
	}
}

func (s *splitPresenceStore) Put(ctx context.Context, p ServerPresence, ttl time.Duration) error {
	if !validPresenceOwner(p.Owner) || ttl < time.Second || ttl > MaxPresenceTTLSeconds*time.Second || ttl%time.Second != 0 {
		return fmt.Errorf("%w: split presence requires an owner and TTL in whole seconds (1..%d)", ErrRangeInvalid, MaxPresenceTTLSeconds)
	}
	p, err := p.validate()
	if err != nil {
		return err
	}
	sid := strconv.FormatInt(int64(p.ServerID), 10)
	key := s.prefix + sid
	prev, err := s.get(ctx, key)
	if err != nil {
		return fmt.Errorf("account: read etcd presence: %w", err)
	}
	if prev != nil {
		ep, ok := s.endpoint(prev, p.ServerID)
		if !ok || ep.Owner != p.Owner {
			return presenceOwnerConflict(p.ServerID)
		}
	}
	body, err := json.Marshal(leasedEndpoint{Addr: p.Addr, WSAddr: p.WSAddr, Tags: p.Tags, Owner: p.Owner})
	if err != nil {
		return err
	}
	lease, err := s.ec.Grant(ctx, int64(ttl/time.Second))
	if err != nil {
		return fmt.Errorf("account: grant presence lease: %w", err)
	}
	if lease == 0 {
		return errPresenceStoreBroken
	}
	put := fetcd.Op{Type: fetcd.OpPut, Key: key, Value: string(body), Lease: lease}
	var r *fetcd.TxnResponse
	if prev == nil {
		r, err = s.admit(ctx, p.ServerID, put)
	} else {
		r, err = s.compare(ctx, key, prev.ModRevision, put)
	}
	// 仅在明确输掉 CAS/名额时释放本调用刚申请的租约。事务响应丢失时可能已经提交，不能 Revoke
	// 来“回滚”；不撤别人的租约（一个租约也可能挂有别的键），无人续期的租约自然到期。
	if errors.Is(err, ErrRangeInvalid) || err == nil && !r.Succeeded {
		clean, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
		_ = s.ec.Revoke(clean, lease)
		cancel()
	}
	if err != nil {
		return fmt.Errorf("account: register etcd presence: %w", err)
	}
	if !r.Succeeded {
		return presenceOwnerConflict(p.ServerID)
	}
	known := "0"
	if p.LoadKnown {
		known = "1"
	}
	sampleCtx, cancel := presenceSampleContext(ctx)
	defer cancel()
	result, err := s.redis.Eval(sampleCtx, splitSamplePut, []string{s.loads + sid}, sid, p.Owner, sampleRevision(r.Revision), strconv.Itoa(p.Load), known, ttl.Milliseconds())
	if err != nil {
		return fmt.Errorf("account: endpoint committed; Redis sample write failed: %w", err)
	}
	if n, ok := result.(int64); !ok || (n != 0 && n != 1) {
		return fmt.Errorf("%w: endpoint committed; invalid Redis sample acknowledgement", errPresenceStoreBroken)
	}
	return nil
}

func (s *splitPresenceStore) Delete(context.Context, int32) error {
	return fmt.Errorf("%w: split presence requires owner-checked withdrawal", ErrRangeInvalid)
}

func (s *splitPresenceStore) DeleteOwned(ctx context.Context, sid int32, owner string) error {
	if sid <= 0 || !validPresenceOwner(owner) {
		return fmt.Errorf("%w: invalid server id or presence owner", ErrRangeInvalid)
	}
	key := s.prefix + strconv.FormatInt(int64(sid), 10)
	v, err := s.get(ctx, key)
	if err != nil || v == nil {
		return err
	}
	ep, ok := s.endpoint(v, sid)
	if !ok || ep.Owner != owner {
		return presenceOwnerConflict(sid)
	}
	r, err := s.compare(ctx, key, v.ModRevision, fetcd.Op{Type: fetcd.OpDelete, Key: key})
	if err != nil {
		return err
	}
	if !r.Succeeded {
		return presenceOwnerConflict(sid)
	}
	// 不碰 Redis：即使晚到也不能删掉接班人的样本。没有对应租约端点的样本不再可见，按自身 TTL 清理。
	return nil
}

// 十进制补齐到固定宽度；Lua 的 number 不能精确比较大于 2^53 的 revision。
func sampleRevision(rev int64) string { return fmt.Sprintf("%019d", rev) }

// 每个 SID 只有一个样本键（不随心跳次数增长）。迟到的写不覆盖新版，也不延长新版的 TTL。
const splitSamplePut = `
local old = redis.call('HGET', KEYS[1], 'sample_id')
if old and old >= ARGV[3] then return 0 end
local t = redis.call('TIME')
local ms = t[1] .. string.format('%03d', math.floor(tonumber(t[2])/1000))
redis.call('HSET',KEYS[1],'server_id',ARGV[1],'owner',ARGV[2],'sample_id',ARGV[3], 'load',ARGV[4],'load_known',ARGV[5],'sampled_at_unix_ms',ms)
redis.call('PEXPIRE',KEYS[1],ARGV[6])
return 1`

const splitSampleList = `
local out = {}
for i,key in ipairs(KEYS) do
  local v = redis.pcall('HMGET',key,'server_id','owner','sample_id','load','load_known','sampled_at_unix_ms')
  if v.err then out[i] = false else out[i] = v end
end
return out`

// 人数不是可达性条件。限制 Redis 的等待；即使父请求预算较短也留出将端点交回调用方的时间。
func presenceSampleContext(ctx context.Context) (context.Context, context.CancelFunc) {
	budget := 500 * time.Millisecond
	if deadline, ok := ctx.Deadline(); ok {
		budget = min(budget, time.Until(deadline)/2)
	}
	return context.WithTimeout(ctx, budget)
}

func (s *splitPresenceStore) List(ctx context.Context) ([]ServerPresence, error) {
	return s.list(ctx, true)
}

// ListEndpoints reads only the authority needed to address and fence a live NATS responder.
// A slow Redis sample backend must not consume a live request's runtime or revalidation budget.
func (s *splitPresenceStore) ListEndpoints(ctx context.Context) ([]ServerPresence, error) {
	return s.list(ctx, false)
}

func (s *splitPresenceStore) list(ctx context.Context, withSamples bool) ([]ServerPresence, error) {
	rows, err := s.ec.GetWithPrefix(ctx, s.prefix)
	if err != nil {
		return nil, fmt.Errorf("account: list etcd presence: %w", err)
	}
	var entries []ServerPresence
	var keys, versions []string
	for _, kv := range rows {
		if kv == nil {
			continue
		}
		sid, ok := s.sid(kv.Key)
		if !ok {
			continue
		}
		p, ok := s.endpoint(kv, sid)
		if !ok {
			continue
		}
		entries = append(entries, p)
		if !withSamples {
			continue
		}
		keys = append(keys, s.loads+strconv.FormatInt(int64(sid), 10))
		versions = append(versions, sampleRevision(kv.ModRevision))
	}
	if len(keys) == 0 {
		return entries, nil
	}
	sampleCtx, cancel := presenceSampleContext(ctx)
	defer cancel()
	r, err := s.redis.Eval(sampleCtx, splitSampleList, keys)
	if err != nil {
		return entries, ctx.Err()
	}
	items, ok := r.([]any)
	if !ok || len(items) != len(entries) {
		return entries, nil
	}
	for i, v := range items {
		fields, ok := v.([]any)
		if !ok || len(fields) != 6 {
			continue
		}
		p := &entries[i]
		if fields[0] != strconv.FormatInt(int64(p.ServerID), 10) || fields[1] != p.Owner || fields[2] != versions[i] || fields[4] != "1" {
			continue
		}
		raw, _ := fields[3].(string)
		load, e := strconv.Atoi(raw)
		ts, _ := fields[5].(string)
		at, te := strconv.ParseInt(ts, 10, 64)
		if e == nil && load >= 0 && te == nil && at > 0 {
			p.Load, p.LoadKnown, p.SampledAtUnixMilli = load, true, at
		}
	}
	return entries, nil
}
