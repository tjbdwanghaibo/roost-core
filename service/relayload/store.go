// Package relayload stores Relay room-count observations, not room records or instance discovery.
// Only the current etcd lease identifies an eligible observation. Redis is never a directory.
package relayload

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	fredis "github.com/tjbdwanghaibo/roost-core/infra/storage/redis"
)

// Ref identifies the exact leased directory entry returned by etcd, including for plain Relays
// without a delivery BootID. Revoking/replacing the lease switches keys: a late old writer can
// refresh only its old key, never the current sample. Both generations age out independently.
type Ref struct {
	Instance string
	Lease    int64
}

type Store struct {
	client fredis.ScriptRunner
	prefix string
}

// New derives the same Redis Cluster hash tag from the entire registry prefix on Relay and Lobby.
// No path cleaning or stripping braces: distinct deployments need distinct sample namespaces.
// Both processes must select the same Redis database/cluster. No I/O happens in the constructor.
func New(redis fredis.ScriptRunner, registryPrefix string) (*Store, error) {
	if redis == nil || strings.TrimSpace(registryPrefix) == "" {
		return nil, errors.New("relay load: Redis and registry prefix are required")
	}
	tag := base64.RawURLEncoding.EncodeToString([]byte(registryPrefix))
	return &Store{client: redis, prefix: "roost:relay-load:v1:{" + tag + "}:"}, nil
}

func (s *Store) key(r Ref) (string, error) {
	if r.Lease == 0 || len(r.Instance) == 0 || len(r.Instance) > 64 {
		return "", errors.New("relay load: invalid instance or missing lease")
	}
	for i := 0; i < len(r.Instance); i++ {
		c := r.Instance[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return "", errors.New("relay load: invalid instance label")
		}
	}
	return s.prefix + r.Instance + ":" + strconv.FormatInt(r.Lease, 10), nil
}

const writeScript = `return redis.call('SET',KEYS[1],ARGV[1],'PX',ARGV[2])`

// Write publishes an absolute count with its expiry in the same command. Never increment for a
// room event: retries, lost reports and a crashed Relay must not leave a permanent counter.
func (s *Store) Write(ctx context.Context, r Ref, rooms int, ttl time.Duration) error {
	k, err := s.key(r)
	if err != nil {
		return err
	}
	if rooms < 0 || ttl.Milliseconds() < 1 {
		return errors.New("relay load: negative rooms or nonpositive millisecond TTL")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	reply, err := s.client.Eval(ctx, writeScript, []string{k}, strconv.Itoa(rooms), ttl.Milliseconds())
	if err != nil {
		return fmt.Errorf("relay load: write Redis sample: %w", err)
	}
	if v, ok := reply.(string); !ok || v != "OK" {
		return errors.New("relay load: unexpected Redis write acknowledgment")
	}
	return nil
}

const readBatch = 256
const readScript = `return redis.call('MGET',unpack(KEYS))`

// Read only fetches the supplied live leases, in bounded same-slot batches; it never scans Redis.
// Absence/malformed data is unknown (no entry). A present zero is an explicit measurement.
func (s *Store) Read(ctx context.Context, refs []Ref) (map[Ref]int, error) {
	result := make(map[Ref]int)
	seen := make(map[Ref]struct{}, len(refs))
	var unique []Ref
	var keys []string
	for _, r := range refs {
		if _, ok := seen[r]; ok {
			continue
		}
		key, err := s.key(r)
		if err != nil {
			return nil, err
		}
		seen[r] = struct{}{}
		unique = append(unique, r)
		keys = append(keys, key)
	}
	for start := 0; start < len(keys); start += readBatch {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		end := min(start+readBatch, len(keys))
		reply, err := s.client.Eval(ctx, readScript, keys[start:end])
		if err != nil {
			return nil, fmt.Errorf("relay load: read Redis samples: %w", err)
		}
		items, ok := reply.([]any)
		if !ok || len(items) != end-start {
			return nil, errors.New("relay load: unexpected Redis batch reply")
		}
		for i, raw := range items {
			v, ok := raw.(string)
			if !ok {
				continue
			}
			n, err := strconv.Atoi(v)
			if err == nil && n >= 0 && strconv.Itoa(n) == v {
				result[unique[start+i]] = n
			}
		}
	}
	return result, nil
}
