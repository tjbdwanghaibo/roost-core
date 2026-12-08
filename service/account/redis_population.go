package account

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"

	"github.com/tjbdwanghaibo/roost-core/infra/storage/versionstore"
)

// PopulationRebuilder is an offline admin capability, never used by the server-selection RPC.
// Upgrade all writers or stop legacy writers before rebuilding: legacy processes do not check the fence.
type PopulationRebuilder interface{ RebuildPopulation(context.Context) error }

type redisPopulation struct {
	client versionstore.RedisClient
	prefix string
}

func (p *redisPopulation) root() string            { return p.prefix + ":population:v1:" }
func (p *redisPopulation) fence() string           { return p.root() + "repair" }
func (p *redisPopulation) ready() string           { return p.root() + "ready" }
func (p *redisPopulation) regs(game string) string { return p.root() + "set:g:" + game }
func (p *redisPopulation) roles(sid int32) string {
	return p.root() + "set:s:" + strconv.FormatInt(int64(sid), 10)
}
func populationJoin[K comparable, V any](p *redisPopulation, entries func(K, V) []versionstore.RedisJoinEntry) *versionstore.RedisJoin[K, V] {
	return &versionstore.RedisJoin[K, V]{FenceKey: p.fence(), Entries: entries}
}

// name identifies a single join bucket. The member is a collision-free binary tuple;
// variable-length parts before the last have an explicit length, integers are varints.
func populationEntry(name string, left bool, member string) versionstore.RedisJoinEntry {
	side, peer := name+":l", name+":r"
	if !left {
		side, peer = peer, side
	}
	return versionstore.RedisJoinEntry{Side: side, Peer: peer, Matches: name + ":m", Member: member}
}
func appendPopulationPart(b []byte, s string) []byte {
	return append(binary.AppendUvarint(b, uint64(len(s))), s...)
}
func accountTuple(id, identity string) string {
	return string(append(appendPopulationPart(nil, id), identity...))
}
func (p *redisPopulation) accountEntries(key string, a Account) []versionstore.RedisJoinEntry {
	if key == "" || key != a.ID || a.Identity == "" || !gameNamePattern.MatchString(a.Game) {
		return nil
	}
	return []versionstore.RedisJoinEntry{populationEntry(p.regs(a.Game), false, accountTuple(key, a.Identity))}
}
func (p *redisPopulation) identityEntries(key string, r IdentityRecord) []versionstore.RedisJoinEntry {
	if key == "" || key != r.Key {
		return nil
	}
	var out []versionstore.RedisJoinEntry
	for game, id := range r.Accounts {
		if id != "" && gameNamePattern.MatchString(game) {
			out = append(out, populationEntry(p.regs(game), true, accountTuple(id, key)))
		}
	}
	return out
}
func bindingTuple(id int64, account, creation string, epoch uint64) string {
	b := binary.AppendUvarint(nil, uint64(id))
	b = binary.AppendUvarint(b, epoch)
	b = appendPopulationPart(b, account)
	return string(append(b, creation...))
}
func (p *redisPopulation) roleEntries(key int64, r Role) []versionstore.RedisJoinEntry {
	if r.PlayerID == 0 || r.PlayerID != key || r.ServerID <= 0 || r.CreationID == "" || r.AccountID == "" {
		return nil
	}
	return []versionstore.RedisJoinEntry{populationEntry(p.roles(r.ServerID), true, bindingTuple(key, r.AccountID, r.CreationID, r.BindEpoch))}
}
func (p *redisPopulation) slotEntries(key string, s Slot) []versionstore.RedisJoinEntry {
	if s.PlayerID == 0 || s.ServerID <= 0 || key != slotKeyFor(s.AccountID, s.ServerID) || s.Creation.ID == "" || s.AccountID == "" {
		return nil
	}
	return []versionstore.RedisJoinEntry{populationEntry(p.roles(s.ServerID), false, bindingTuple(s.PlayerID, s.AccountID, s.Creation.ID, s.BindEpoch))}
}

// Each refresh replaces exactly one game's entire sample. No SID from an earlier sample
// acquires a later timestamp. Missing field = unknown; present field with "0" = observed zero.
// Redis TIME is taken inside the operation, so concurrent refreshes cannot publish out of order.
// KEYS = ready, snapshot, registration match set, requested role match sets. No keyspace search.
const populationQueryScript = `
local mode=ARGV[1]
local out={}
if redis.call('GET',KEYS[1])~='yes' then return {} end
if mode=='periodic' then
 local stamp=redis.call('HGET',KEYS[2],'time')
 if not stamp then return {} end
 out[1]=stamp;out[2]=redis.call('HGET',KEYS[2],'registered') or ''
 for i=2,#ARGV do out[i+1]=redis.call('HGET',KEYS[2],ARGV[i]) or '' end
else
 local time=redis.call('TIME');out[1]=tostring(time[1]*1000+math.floor(time[2]/1000))
 for i=3,#KEYS do out[i-1]=tostring(redis.call('SCARD',KEYS[i])) end
 if mode=='refresh' then
  redis.call('DEL',KEYS[2]);redis.call('HSET',KEYS[2],'time',out[1],'registered',out[2])
  for i=2,#ARGV do redis.call('HSET',KEYS[2],ARGV[i],out[i+1]) end
 end
end
return out
`

// ErrPopulationUninitialized tells the operator that a snapshot could not be refreshed
// because no certified baseline exists; it is not a zero count. Live reads return unknown.
var ErrPopulationUninitialized = errors.New("account: population index not initialized; run an offline population rebuild")

func (p *redisPopulation) ReadPopulation(ctx context.Context, game string, ids []int32, mode string) (PopulationCounts, error) {
	if mode != "live" && mode != "periodic" {
		return PopulationCounts{}, fmt.Errorf("%w: invalid population mode", ErrRangeInvalid)
	}
	return p.population(ctx, game, ids, mode)
}
func (p *redisPopulation) RefreshPopulation(ctx context.Context, game string, ids []int32) (PopulationCounts, error) {
	return p.population(ctx, game, ids, "refresh")
}
func (p *redisPopulation) population(ctx context.Context, game string, ids []int32, mode string) (PopulationCounts, error) {
	if !gameNamePattern.MatchString(game) {
		return PopulationCounts{}, ErrGameInvalid
	}
	ids, err := populationSIDs(ids)
	if err != nil {
		return PopulationCounts{}, err
	}
	keys := []string{p.ready(), p.root() + "snapshot:" + game, p.regs(game) + ":m"}
	args := []any{mode}
	for _, sid := range ids {
		keys = append(keys, p.roles(sid)+":m")
		args = append(args, strconv.FormatInt(int64(sid), 10))
	}
	result, err := p.client.Eval(ctx, populationQueryScript, keys, args...)
	if err != nil {
		return PopulationCounts{}, err
	}
	parts, ok := result.([]any)
	if !ok {
		return PopulationCounts{}, fmt.Errorf("account: malformed population reply %T", result)
	}
	if len(parts) == 0 {
		if mode == "refresh" {
			return PopulationCounts{}, ErrPopulationUninitialized
		}
		return PopulationCounts{}, nil
	}
	if len(parts) != 2+len(ids) {
		return PopulationCounts{}, fmt.Errorf("account: malformed population length %d", len(parts))
	}
	out := PopulationCounts{Roles: make(map[int32]int64, len(ids))}
	for i, part := range parts {
		s, ok := part.(string)
		if !ok {
			return PopulationCounts{}, fmt.Errorf("account: malformed population integer %T", part)
		}
		if s == "" && i >= 2 {
			continue
		}
		n, e := strconv.ParseInt(s, 10, 64)
		if e != nil || n < 0 || (i == 0 && n == 0) {
			return PopulationCounts{}, fmt.Errorf("account: invalid population integer %q", s)
		}
		switch i {
		case 0:
			out.AsOfUnixMilli = n
		case 1:
			out.Registered = n
			out.RegisteredKnown = true
		default:
			out.Roles[ids[i-2]] = n
		}
	}
	return out, nil
}

var _ PopulationStore = (*redisPopulation)(nil)
