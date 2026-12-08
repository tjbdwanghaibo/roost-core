package account

import (
	"context"
	"strconv"
)

// 仅供显式选用旧 RedisPresenceStore 的调用方。给新 manager 提供同一 RPC 也不意味着可以把
// “检查属主，再删”拆成两个往返；新生产后端从不访问这个旧哈希。
const legacyOwnedPresenceDelete = `
local v = redis.call('HGET', KEYS[1], ARGV[1])
if not v then return 1 end
local sep = string.find(v,'|',1,true)
if not sep then return 0 end
local expires = tonumber(string.sub(v,1,sep-1))
local t = redis.call('TIME')
if expires and expires <= tonumber(t[1])*1000 + math.floor(tonumber(t[2])/1000) then return 1 end
local ok,p = pcall(cjson.decode,string.sub(v,sep+1))
if not ok or type(p) ~= 'table' or p.owner ~= ARGV[2] then return 0 end
return redis.call('HDEL', KEYS[1], ARGV[1])`

// DeleteOwned 仅撤销属于 owner 的旧格式心跳。
func (store *RedisPresenceStore) DeleteOwned(ctx context.Context, sid int32, owner string) error {
	if sid <= 0 || !validPresenceOwner(owner) {
		return ErrRangeInvalid
	}
	r, err := store.client.Eval(ctx, legacyOwnedPresenceDelete, []string{store.key}, strconv.FormatInt(int64(sid), 10), owner)
	if err != nil {
		return err
	}
	if n, ok := r.(int64); !ok || n != 1 {
		return presenceOwnerConflict(sid)
	}
	return nil
}
