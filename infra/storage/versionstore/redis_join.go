package versionstore

import (
	"context"
	"fmt"
	"math"
	"strconv"

	fredis "github.com/tjbdwanghaibo/roost-core/infra/storage/redis"
)

// RedisJoin projects each record to one side of an equijoin. Every tuple on a
// given side must identify exactly one authority record (include its key).
// All keys, including FenceKey and an optional ZSET index, share a hash slot.
// FenceKey is a maintenance lease: only changes to projected tuples are held
// during repair. Ordinary profile, timestamp and credential writes continue.
type RedisJoin[K comparable, T any] struct {
	FenceKey string
	Entries  func(K, T) []RedisJoinEntry
}

// RedisJoinEntry describes three sets: this record's projection, its peer's
// projection, and their materialized intersection. Member is opaque bytes;
// e.g. int64 IDs never pass through Lua's floating-point representation.
type RedisJoinEntry struct{ Side, Peer, Matches, Member string }
type joinChange struct {
	entry RedisJoinEntry
	add   bool
}

func joinChanges(old, next []RedisJoinEntry) []joinChange {
	if len(old) == 0 && len(next) == 0 {
		return nil
	}
	if len(old) == 1 && len(next) == 1 && old[0] == next[0] {
		return nil
	}
	delta := make(map[RedisJoinEntry]int8, len(old)+len(next))
	for _, e := range old {
		delta[e] = -1
	}
	for _, e := range next {
		if _, existed := delta[e]; !existed {
			delta[e] = 1
		} else if delta[e] == -1 {
			delta[e] = 0
		}
	}
	var changes []joinChange
	for e, sign := range delta {
		if sign != 0 {
			changes = append(changes, joinChange{e, sign > 0})
		}
	}
	return changes
}

// KEYS: maintenance lease, authority, optional ZSET (else lease again), then
// groups of three sets. Check all command types and the CAS before the first
// mutation: Redis does not roll back a script that fails halfway through.
const joinedScript = `
local lease = redis.call('GET', KEYS[1])
if ARGV[1]=='restore' then
 if lease ~= ARGV[2] then return redis.error_reply('join rebuild lease lost') end
else
 if lease then return redis.error_reply('join rebuild in progress; retry later') end
 local current=redis.call('GET',KEYS[2])
 if ARGV[1]=='new' then
  if current then return 0 end
 elseif current~=ARGV[2] then return 0 end
end
if ARGV[4]~='' then
 local t=redis.call('TYPE',KEYS[3]).ok
 if t~='none' and t~='zset' then return redis.error_reply('invalid join secondary index type') end
end
for i=4,#KEYS do
 local t=redis.call('TYPE',KEYS[i]).ok
 if t~='none' and t~='set' then return redis.error_reply('invalid join set type') end
end
-- Redis 7+ checks caller ACLs inside scripts too. Refuse missing rights
-- before writing authority (e.g. an installer forgot SADD on the new keys).
if redis.acl_check_cmd then
 local function permit(cmd,...)
  if not redis.acl_check_cmd(cmd,...) then error('no permission for join operation '..cmd) end
 end
 if ARGV[1]=='delete' then permit('DEL',KEYS[2])
 elseif ARGV[1]~='restore' then permit('SET',KEYS[2],'') end
 if ARGV[4]=='add' then permit('ZADD',KEYS[3],ARGV[6],ARGV[5])
 elseif ARGV[4]=='del' then permit('ZREM',KEYS[3],ARGV[5]) end
 for k=4,#KEYS,3 do
  if ARGV[7+2*((k-4)/3)]=='add' then
   permit('SADD',KEYS[k],'x');permit('SISMEMBER',KEYS[k+1],'x');permit('SADD',KEYS[k+2],'x')
  else
   permit('SREM',KEYS[k],'x');permit('SREM',KEYS[k+2],'x')
  end
 end
end
if ARGV[1]=='delete' then redis.call('DEL',KEYS[2])
elseif ARGV[1]~='restore' then redis.call('SET',KEYS[2],ARGV[3]) end
if ARGV[4]=='add' then redis.call('ZADD',KEYS[3],ARGV[6],ARGV[5])
elseif ARGV[4]=='del' then redis.call('ZREM',KEYS[3],ARGV[5]) end
local a=7
for k=4,#KEYS,3 do
 local m=ARGV[a+1]
 if ARGV[a]=='add' then
  redis.call('SADD',KEYS[k],m)
  if redis.call('SISMEMBER',KEYS[k+1],m)==1 then redis.call('SADD',KEYS[k+2],m) end
 else
  redis.call('SREM',KEYS[k],m); redis.call('SREM',KEYS[k+2],m)
 end
 a=a+2
end
return 1
`

func sendJoin(ctx context.Context, c fredis.ScriptRunner, keys []string, args []any, changes []joinChange) (bool, error) {
	reserved := [3]string{keys[0], keys[1], keys[2]}
	for _, change := range changes {
		e := change.entry
		if e.Side == e.Peer || e.Peer == e.Matches || e.Side == e.Matches || e.Member == "" {
			return false, fmt.Errorf("%w: invalid join tuple", fredis.ErrCASInvalidCommand)
		}
		for _, k := range []string{e.Side, e.Peer, e.Matches} {
			if k == "" || k == reserved[0] || k == reserved[1] || k == reserved[2] {
				return false, fmt.Errorf("%w: invalid join set key", fredis.ErrCASInvalidCommand)
			}
			keys = append(keys, k)
		}
		op := "del"
		if change.add {
			op = "add"
		}
		args = append(args, op, e.Member)
	}
	v, err := c.Eval(ctx, joinedScript, keys, args...)
	if err != nil {
		return false, err
	}
	n, ok := v.(int64)
	if !ok || (n != 0 && n != 1) {
		return false, fmt.Errorf("versionstore: unexpected join reply %v", v)
	}
	return n == 1, nil
}

func (s *RedisStore[K, T]) sendJoined(ctx context.Context, w *pendingWrite) (bool, error) {
	fence := w.joinFence
	op := "write"
	if w.base == nil {
		op = "new"
	}
	if w.kind == writeDelete {
		op = "delete"
	}
	zkey, zop, member, score := fence, "", "", ""
	if i := w.index; i != nil {
		zkey, zop, member = i.Key, "del", i.Member
		if !i.Remove {
			if math.IsNaN(i.Score) {
				return false, fredis.ErrCASInvalidCommand
			}
			zop = "add"
			score = strconv.FormatFloat(i.Score, 'f', -1, 64)
		}
	} else if w.kind == writeDelete && len(w.deleteKeys) > 1 {
		zkey, zop, member = w.deleteKeys[1], "del", w.deleteMember
	}
	return sendJoin(ctx, s.client, []string{fence, w.key, zkey}, []any{op, string(w.base), string(w.next), zop, member, score}, w.join)
}

// RestoreRedisJoin adds a batch from authoritative records, only while the
// supplied lease is still ours. Repeated members (Redis SCAN can repeat keys)
// are idempotent. Restores never rewrite authority values or their versions.
func RestoreRedisJoin(ctx context.Context, c fredis.ScriptRunner, fence, lease string, entries []RedisJoinEntry) error {
	if len(entries) == 0 {
		return nil
	}
	changes := make([]joinChange, len(entries))
	for i, e := range entries {
		changes[i] = joinChange{e, true}
	}
	_, err := sendJoin(ctx, c, []string{fence, fence, fence}, []any{"restore", lease, "", "", "", ""}, changes)
	return err
}
