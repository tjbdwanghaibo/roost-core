package account

import (
	"context"
	"crypto/rand"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/tjbdwanghaibo/roost-core/infra/storage/versionstore"
)

// Offline, bounded Redis work per command. A crash cannot strand a permanent
// write lock; without the completion marker consumers see unknown. While the
// lease is held ONLY tuple-changing writes are refused. Rebuild may run against
// upgraded writers (they must retry); stop legacy writers and Cluster resharding
// before calibration. Do not SCAN a replica or a random cluster node: the fence
// key routes each SCAN to this prefix's primary. Every accessed key is declared.
const rebuildLeaseMS = 60_000
const rebuildStart = `
if not redis.call('SET',KEYS[1],ARGV[1],'NX','PX',ARGV[2]) then return redis.error_reply('population rebuild already running') end
redis.call('SET',KEYS[2],'rebuilding'); return 1
`
const rebuildScan = `
if redis.call('GET',KEYS[1])~=ARGV[1] then return redis.error_reply('population rebuild lease lost') end
redis.call('PEXPIRE',KEYS[1],ARGV[2]);return redis.call('SCAN',ARGV[3],'MATCH',ARGV[4],'COUNT',128)
`
const rebuildDrop = `
if redis.call('GET',KEYS[1])~=ARGV[1] then return redis.error_reply('population rebuild lease lost') end
for i=2,#KEYS do redis.call('UNLINK',KEYS[i]) end;return 1
`
const rebuildEnd = `
if redis.call('GET',KEYS[1])~=ARGV[1] then return redis.error_reply('population rebuild lease lost') end
if ARGV[2]=='publish' then redis.call('SET',KEYS[2],'yes') end
if ARGV[2]=='legacy' then redis.call('SET',KEYS[2],'requires-rebuild') end
redis.call('DEL',KEYS[1]);return 1
`

var redisGlobEscape = strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`)

func (p *redisPopulation) scanPopulation(ctx context.Context, token, prefix string, visit func([]string) error) error {
	cursor := "0"
	pattern := redisGlobEscape.Replace(prefix) + "*"
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		raw, err := p.client.Eval(ctx, rebuildScan, []string{p.fence()}, token, rebuildLeaseMS, cursor, pattern)
		if err != nil {
			return err
		}
		pair, ok := raw.([]any)
		if !ok || len(pair) != 2 {
			return fmt.Errorf("account: invalid population SCAN reply %T", raw)
		}
		cursor, ok = pair[0].(string)
		if !ok {
			return fmt.Errorf("account: invalid SCAN cursor %T", pair[0])
		}
		page, ok := pair[1].([]any)
		if !ok {
			return fmt.Errorf("account: invalid SCAN page %T", pair[1])
		}
		keys := make([]string, 0, len(page))
		for _, item := range page {
			k, ok := item.(string)
			if !ok || !strings.HasPrefix(k, prefix) {
				return fmt.Errorf("account: SCAN returned a key outside the requested prefix")
			}
			keys = append(keys, k)
		}
		if len(keys) > 0 {
			if err := visit(keys); err != nil {
				return err
			}
		}
		if cursor == "0" {
			return nil
		}
	}
}

func (p *redisPopulation) RebuildPopulation(ctx context.Context) error {
	stores, err := NewRedisStores(p.client, p.prefix, 0)
	if err != nil {
		return err
	}
	token := rand.Text()
	control := []string{p.fence(), p.ready()}
	if _, err = p.client.Eval(ctx, rebuildStart, control, token, rebuildLeaseMS); err != nil {
		return err
	}
	published := false
	defer func() {
		if !published {
			stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			_, _ = p.client.Eval(stop, rebuildEnd, control, token, "abort")
		}
	}()
	for _, prefix := range []string{p.root() + "set:", p.root() + "snapshot:"} {
		if err := p.scanPopulation(ctx, token, prefix, func(keys []string) error {
			_, e := p.client.Eval(ctx, rebuildDrop, append([]string{p.fence()}, keys...), token)
			return e
		}); err != nil {
			return err
		}
	}
	for _, family := range []string{"acct", "ident", "role", "slot"} {
		prefix := p.prefix + ":" + family + ":"
		err := p.scanPopulation(ctx, token, prefix, func(keys []string) error {
			var batch []versionstore.RedisJoinEntry
			flush := func() error {
				err := versionstore.RestoreRedisJoin(ctx, p.client, p.fence(), token, batch)
				batch = nil
				return err
			}
			for _, full := range keys {
				key := full[len(prefix):]
				var entries []versionstore.RedisJoinEntry
				switch family {
				case "acct":
					v, found, e := stores.Accounts.Get(ctx, key)
					if e != nil {
						return e
					}
					if found {
						entries = p.accountEntries(key, v.Value)
					}
				case "ident":
					v, found, e := stores.Identities.Get(ctx, key)
					if e != nil {
						return e
					}
					if found {
						entries = p.identityEntries(key, v.Value)
					}
				case "role":
					id, e := strconv.ParseInt(key, 10, 64)
					if e != nil || strconv.FormatInt(id, 10) != key {
						return fmt.Errorf("account: malformed role key under prefix")
					}
					v, found, e := stores.Roles.Get(ctx, id)
					if e != nil {
						return e
					}
					if found {
						entries = p.roleEntries(id, v.Value)
					}
				case "slot":
					v, found, e := stores.Slots.Get(ctx, key)
					if e != nil {
						return e
					}
					if found {
						entries = p.slotEntries(key, v.Value)
					}
				}
				for _, entry := range entries {
					batch = append(batch, entry)
					if len(batch) == 64 {
						if e := flush(); e != nil {
							return e
						}
					}
				}
			}
			return flush()
		})
		if err != nil {
			return fmt.Errorf("account: rebuild population from %s: %w", family, err)
		}
	}
	_, err = p.client.Eval(ctx, rebuildEnd, control, token, "publish")
	published = err == nil
	return err
}

// PopulationInitializer certifies a never-used namespace at startup; it is not a query path.
// initialized=true: newly certified empty. false,nil: already ready. On existing authority or
// an interrupted repair it returns ErrPopulationUninitialized; only offline calibration recovers.
type PopulationInitializer interface {
	EnsurePopulationReady(context.Context) (initialized bool, err error)
}

const ensurePopulationStart = `
local marker=redis.call('GET',KEYS[2]);if marker=='yes' then return 0 end
if redis.call('EXISTS',KEYS[1])==1 then return 2 end
if marker then return 3 end
redis.call('SET',KEYS[1],ARGV[1],'PX',ARGV[2]);return 1
`

func (p *redisPopulation) EnsurePopulationReady(ctx context.Context) (bool, error) {
	control := []string{p.fence(), p.ready()}
	token := rand.Text()
	for {
		result, err := p.client.Eval(ctx, ensurePopulationStart, control, token, rebuildLeaseMS)
		if err != nil {
			return false, err
		}
		switch result {
		case int64(0):
			return false, nil
		case int64(1):
			done := false
			defer func() {
				if !done {
					stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
					defer cancel()
					_, _ = p.client.Eval(stop, rebuildEnd, control, token, "abort")
				}
			}()
			// One cursor traversal on this primary, only on first enablement. No account counter
			// shortcut: an imported or damaged legacy database need not have kept its allocator key.
			err := p.scanPopulation(ctx, token, p.prefix+":", func(keys []string) error {
				for _, key := range keys {
					suffix := key[len(p.prefix)+1:]
					if suffix == "account_id" {
						return ErrPopulationUninitialized
					}
					for _, name := range []string{"acct:", "ident:", "slot:", "role:", "population:v1:set:", "population:v1:snapshot:"} {
						if strings.HasPrefix(suffix, name) {
							return ErrPopulationUninitialized
						}
					}
				}
				return nil
			})
			if err != nil && err != ErrPopulationUninitialized {
				return false, err
			}
			op := "publish"
			if err != nil {
				op = "legacy"
			}
			_, e := p.client.Eval(ctx, rebuildEnd, control, token, op)
			if e != nil {
				return false, e
			}
			done = true
			return err == nil, err
		case int64(2):
			select {
			case <-ctx.Done():
				return false, ctx.Err()
			case <-time.After(100 * time.Millisecond):
			}
		case int64(3):
			return false, ErrPopulationUninitialized
		default:
			return false, fmt.Errorf("account: invalid population initialization reply %v", result)
		}
	}
}

var _ PopulationInitializer = (*redisPopulation)(nil)
var _ PopulationRebuilder = (*redisPopulation)(nil)
