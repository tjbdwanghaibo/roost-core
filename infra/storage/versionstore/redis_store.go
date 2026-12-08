package versionstore

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	fredis "github.com/tjbdwanghaibo/roost-core/infra/storage/redis"
)

// RedisClient is the slice of redis.IRedis that RedisStore uses. Taking the
// narrow interface documents exactly which backend capability the store
// depends on, and lets a test supply an evaluating double without stubbing a
// whole client. A real *redis client satisfies it unchanged.
type RedisClient interface {
	fredis.ScriptRunner
	Get(ctx context.Context, key string) ([]byte, error)
	Del(ctx context.Context, keys ...string) (int64, error)
}

// RedisConfig configures a RedisStore.
type RedisConfig[K comparable, T any] struct {
	// Prefix is prepended to every rendered key. It is also the store label of
	// the compare-and-set counters (MetricCompareAndSet / MetricConflict), so it
	// must be a fixed name per store, never something that varies per key.
	Prefix string
	// KeyOf renders a key; required.
	KeyOf KeyFunc[K]
	// Codec encodes and decodes the value; required.
	Codec Codec[T]
	// TTL, when positive, expires stored values. Note that a TTL on
	// versioned state loses the version along with the value, so a key that
	// expires and is written again restarts at version 1 — only use it for
	// state whose absence is a valid outcome.
	TTL time.Duration
	// MaxAttempts bounds the retry loop; zero means DefaultMaxAttempts.
	MaxAttempts int
	// RetryBackoff is the base delay before re-reading after a lost
	// compare-and-set; zero means DefaultRetryBackoff. It grows exponentially
	// with jitter, capped at 32x the base.
	//
	// Retrying immediately is what makes contention look like failure: N
	// writers on one key all lose, all retry in lockstep, and exhaust the
	// budget together. Reporting that as a conflict gives the caller an error
	// indistinguishable from an unreachable backend — the defect this
	// primitive exists to remove, not reproduce. Set it to a negative value to
	// disable sleeping (tests that want to exercise exhaustion quickly).
	RetryBackoff time.Duration
	// Sleep is the delay function; nil means time.Sleep. Test seam.
	Sleep func(time.Duration)
	// WriteTokenHistory is how many write tokens each stored value keeps;
	// zero means DefaultWriteTokenHistory. A write whose reply was lost
	// is recognised by its token while the key keeps it; after that many later
	// writes the store answers ErrOutcomeUnknown instead. Each token costs 12
	// bytes per key.
	WriteTokenHistory int
	// Index, when set, is a durable index of the entries a reader has work
	// for, maintained in the SAME write as the value.
	//
	// A caller that keeps such an index outside the store has two writes and
	// therefore a window: the record lands, the process dies, and the record
	// is in no index — for a paid order that means a payment no background
	// loop can ever find. Inside the store it is one script:
	// the entry moves if and only if the compare-and-set applies.
	Index *RedisIndex[T]
	// Join 维护两个持久集合投影的交集；只允许无 TTL 的权威记录。
	Join *RedisJoin[K, T]
}

// RedisIndex describes the sorted-set index a store maintains beside its
// values. The score is what a reader pages by — typically when the entry is
// next worth looking at — and include is what makes the index a WORK LIST
// rather than a copy of the keyspace: a value the reader has nothing to do
// with is retired from it by the write that made it so.
type RedisIndex[T any] struct {
	// Key is the one sorted set every value is indexed in. Exactly one of Key
	// and KeyOf is set.
	Key string
	// KeyOf returns the sorted set ONE value belongs in, for the shape where
	// the work list is per owner rather than global — "what is owed to game
	// server 3" is a bounded question, "everything owed, filtered" is not.
	//
	// It must depend only on parts of the value that never change: a write
	// touches the key it computes NOW, so a value whose index key moved
	// leaves its old entry behind with nothing to retire it.
	KeyOf func(T) string
	Entry func(T) (score float64, include bool)
}

// indexKeyFor is the sorted set one value belongs in.
func (index *RedisIndex[T]) indexKeyFor(value T) string {
	if index.KeyOf != nil {
		return index.KeyOf(value)
	}
	return index.Key
}

// RedisStore keeps versioned values as a framed envelope
// "<version>|<token>|…\n<payload>" under one key, and mutates them with
// fredis.CompareAndSet. The tokens are the key's most recent writes, newest
// first (write_token.go): they are how a write whose reply was lost recognises
// itself.
//
// The compare is on the exact bytes that were read, so it is a version compare
// in effect: the version leads the envelope and the payload cannot change
// without the version changing. Passing back the bytes as read — rather than
// re-encoding the previous value — is what keeps a serialization change from
// wedging writes across a rolling deploy.
type RedisStore[K comparable, T any] struct {
	client RedisClient
	cfg    RedisConfig[K, T]
}

func NewRedisStore[K comparable, T any](client RedisClient, cfg RedisConfig[K, T]) (*RedisStore[K, T], error) {
	if client == nil {
		return nil, fmt.Errorf("versionstore: redis client is nil")
	}
	if cfg.KeyOf == nil {
		return nil, fmt.Errorf("versionstore: key func is nil")
	}
	if cfg.Codec == nil {
		return nil, ErrCodecNil
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = DefaultMaxAttempts
	}
	if cfg.RetryBackoff == 0 {
		cfg.RetryBackoff = DefaultRetryBackoff
	}
	if cfg.Sleep == nil {
		cfg.Sleep = time.Sleep
	}
	if cfg.WriteTokenHistory < 0 {
		return nil, fmt.Errorf("versionstore: write token history %d is negative", cfg.WriteTokenHistory)
	}
	if cfg.WriteTokenHistory == 0 {
		cfg.WriteTokenHistory = DefaultWriteTokenHistory
	}
	if cfg.Join != nil && (cfg.Join.Entries == nil || cfg.Join.FenceKey == "" || cfg.TTL != 0) {
		return nil, fmt.Errorf("versionstore: a join requires durable records, an entry function and a rebuild fence key")
	}
	if cfg.Index != nil {
		fixed := strings.TrimSpace(cfg.Index.Key) != ""
		if fixed == (cfg.Index.KeyOf != nil) {
			return nil, fmt.Errorf("versionstore: an index needs exactly one of Key (one set for every value) and KeyOf (one set per owner)")
		}
		if cfg.Index.Entry == nil {
			return nil, fmt.Errorf("versionstore: index entry func is required")
		}
	}
	return &RedisStore[K, T]{client: client, cfg: cfg}, nil
}

// indexEntry is the index side of one write. A store without an index returns
// nil and the script stays single-key.
func (s *RedisStore[K, T]) indexEntry(key K, value T) *fredis.CompareAndSetIndex {
	if s.cfg.Index == nil {
		return nil
	}
	member := s.cfg.KeyOf(key)
	if member == "" {
		return nil
	}
	score, include := s.cfg.Index.Entry(value)
	indexKey := s.cfg.Index.indexKeyFor(value)
	if indexKey == "" {
		return nil
	}
	return &fredis.CompareAndSetIndex{
		Key: indexKey, Member: member, Score: score, Remove: !include,
	}
}

// IndexDue returns up to limit indexed keys whose score is at or below
// maxScore, lowest first.
//
// Lowest first is the fairness property: an entry whose work failed moves its
// own score forward, so it cannot sit at the head of every page and starve
// what is queued behind it. The limit is the caller's batch, not a page
// cursor — the next call starts from the lowest score again, which is what a
// retry loop wants.
func (s *RedisStore[K, T]) IndexDue(ctx context.Context, maxScore float64, limit int) ([]string, error) {
	if s.cfg.Index == nil {
		return nil, fmt.Errorf("versionstore: this store has no index")
	}
	if s.cfg.Index.KeyOf != nil {
		return nil, fmt.Errorf("versionstore: this store indexes per owner; read one owner's set with IndexDueIn")
	}
	return s.IndexDueIn(ctx, s.cfg.Index.Key, maxScore, limit)
}

// IndexDueIn reads one named index set, for a store whose index is per owner.
func (s *RedisStore[K, T]) IndexDueIn(ctx context.Context, indexKey string, maxScore float64, limit int) ([]string, error) {
	return s.indexRange(ctx, indexKey, maxScore, 0, limit)
}

// IndexPage 是 IndexDue 带偏移的版本：跳过分数不高于 maxScore 的前 offset 个条目，再取至多 limit 个，分数低的在前。
// 给要把整个清单读完的读者用（列举、运维查看），不是给重试循环用——那里每次都该从最低分重新读（见 IndexDue）。
// 读与读之间清单会变，按偏移翻页可能漏掉或重复个别条目；调用方按值再核对一次。
func (s *RedisStore[K, T]) IndexPage(ctx context.Context, maxScore float64, offset, limit int) ([]string, error) {
	if s.cfg.Index == nil {
		return nil, fmt.Errorf("versionstore: this store has no index")
	}
	if s.cfg.Index.KeyOf != nil {
		return nil, fmt.Errorf("versionstore: this store indexes per owner; page one owner's set with IndexDueIn")
	}
	if offset < 0 {
		return nil, fmt.Errorf("versionstore: index offset %d is negative", offset)
	}
	return s.indexRange(ctx, s.cfg.Index.Key, maxScore, offset, limit)
}

func (s *RedisStore[K, T]) indexRange(ctx context.Context, indexKey string, maxScore float64, offset, limit int) ([]string, error) {
	if s.cfg.Index == nil {
		return nil, fmt.Errorf("versionstore: this store has no index")
	}
	if strings.TrimSpace(indexKey) == "" {
		return nil, fmt.Errorf("versionstore: index key is empty")
	}
	if limit <= 0 {
		return nil, nil
	}
	raw, err := s.client.Eval(ctx, indexDueScript, []string{indexKey},
		strconv.FormatFloat(maxScore, 'f', -1, 64), strconv.Itoa(limit), strconv.Itoa(offset))
	if err != nil {
		return nil, err
	}
	items, ok := raw.([]any)
	if !ok {
		if typed, converted := raw.([]interface{}); converted {
			items = typed
		} else if raw == nil {
			return nil, nil
		} else {
			return nil, fmt.Errorf("versionstore: unexpected index reply %T", raw)
		}
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		switch typed := item.(type) {
		case string:
			out = append(out, typed)
		case []byte:
			out = append(out, string(typed))
		default:
			return nil, fmt.Errorf("versionstore: unexpected index member %T", item)
		}
	}
	return out, nil
}

// IndexRemove drops one member from the index without touching its value.
//
// This removal is unconditional. A preceding Get does not protect against
// concurrent creation; use IndexRemoveIfAbsent for missing-value cleanup.
func (s *RedisStore[K, T]) IndexRemove(ctx context.Context, key K) (bool, error) {
	if s.cfg.Index == nil {
		return false, fmt.Errorf("versionstore: this store has no index")
	}
	if s.cfg.Index.KeyOf != nil {
		return false, fmt.Errorf("versionstore: this store indexes per owner; name the set with IndexRemoveIn")
	}
	return s.IndexRemoveIn(ctx, s.cfg.Index.Key, key)
}

// IndexRemoveIn drops one member from a named index set.
func (s *RedisStore[K, T]) IndexRemoveIn(ctx context.Context, indexKey string, key K) (bool, error) {
	if s.cfg.Index == nil {
		return false, fmt.Errorf("versionstore: this store has no index")
	}
	if strings.TrimSpace(indexKey) == "" {
		return false, fmt.Errorf("versionstore: index key is empty")
	}
	member := s.cfg.KeyOf(key)
	if member == "" {
		return false, ErrKeyEmpty
	}
	raw, err := s.client.Eval(ctx, indexRemoveScript, []string{indexKey}, member)
	if err != nil {
		return false, err
	}
	removed, _ := raw.(int64)
	return removed > 0, nil
}

const indexRemoveScript = `
return redis.call("ZREM", KEYS[1], ARGV[1])
`

// IndexRemoveIfAbsent retires a fixed-index member only while its value key
// does not exist. Absence and removal share one script so concurrent creation
// cannot lose its work-list entry. Existing values, including malformed or
// empty envelopes, are preserved. Both keys must share a slot on Redis Cluster.
// A transport error leaves the outcome unknown; the operation is safe to retry.
func (s *RedisStore[K, T]) IndexRemoveIfAbsent(ctx context.Context, key K) (bool, error) {
	if s.cfg.Index == nil {
		return false, fmt.Errorf("versionstore: this store has no index")
	}
	if s.cfg.Index.KeyOf != nil {
		return false, fmt.Errorf("versionstore: conditional absence cleanup requires a fixed index")
	}
	redisKey, err := s.key(key)
	if err != nil {
		return false, err
	}
	raw, err := s.client.Eval(ctx, indexRemoveIfAbsentScript, []string{redisKey, s.cfg.Index.Key}, s.cfg.KeyOf(key))
	if err != nil {
		return false, err
	}
	removed, ok := raw.(int64)
	if !ok || (removed != 0 && removed != 1) {
		return false, fmt.Errorf("versionstore: unexpected conditional index removal result %v", raw)
	}
	return removed == 1, nil
}

const indexRemoveIfAbsentScript = `
if redis.call("EXISTS", KEYS[1]) ~= 0 then
  return 0
end
return redis.call("ZREM", KEYS[2], ARGV[1])
`

const indexDueScript = `
return redis.call("ZRANGEBYSCORE", KEYS[1], "-inf", ARGV[1], "LIMIT", ARGV[3], ARGV[2])
`

func (s *RedisStore[K, T]) key(key K) (string, error) {
	rendered := s.cfg.KeyOf(key)
	if rendered == "" {
		return "", ErrKeyEmpty
	}
	return s.cfg.Prefix + rendered, nil
}

// readRaw returns the stored envelope alongside the decoded value, because
// Update needs the exact bytes for the compare and the value for mutate.
func (s *RedisStore[K, T]) readRaw(ctx context.Context, redisKey string) (raw []byte, value Versioned[T], found bool, err error) {
	stored, err := s.client.Get(ctx, redisKey)
	if err != nil {
		if isRedisMiss(err) {
			return nil, Versioned[T]{}, false, nil
		}
		return nil, Versioned[T]{}, false, err
	}
	if stored == nil {
		return nil, Versioned[T]{}, false, nil
	}
	decoded, err := s.decodeEnvelope(stored)
	if err != nil {
		return nil, Versioned[T]{}, false, err
	}
	return stored, decoded, true, nil
}

func (s *RedisStore[K, T]) Get(ctx context.Context, key K) (Versioned[T], bool, error) {
	redisKey, err := s.key(key)
	if err != nil {
		return Versioned[T]{}, false, err
	}
	_, value, found, err := s.readRaw(ctx, redisKey)
	return value, found, err
}

func (s *RedisStore[K, T]) Update(ctx context.Context, key K, mutate Mutate[T]) (Versioned[T], bool, error) {
	if mutate == nil {
		return Versioned[T]{}, false, fmt.Errorf("versionstore: mutate is nil")
	}
	redisKey, err := s.key(key)
	if err != nil {
		return Versioned[T]{}, false, err
	}
	remaining := s.cfg.MaxAttempts
	if write := resumedWrite(ctx, redisKey); write != nil {
		result, done, err := s.resumeUpdate(ctx, write, mutate, &remaining)
		if done || err != nil {
			return result, done, err
		}
		// The earlier write provably did not land: this call performs it.
	}

	raw, current, found, err := s.readRaw(ctx, redisKey)
	if err != nil {
		return Versioned[T]{}, false, err
	}
	for attempt := 0; remaining > 0; attempt++ {
		// Snapshot the projection before mutate (T may contain a map or pointer).
		// Re-decoding the old envelope would copy an entire role profile on every write.
		var oldEntries []RedisJoinEntry
		if found && s.cfg.Join != nil {
			oldEntries = s.cfg.Join.Entries(key, current.Value)
		}
		next, save, err := mutate(current.Value, found)
		if err != nil {
			return Versioned[T]{}, false, err
		}
		if !save {
			return current, false, nil
		}
		// A missing key must be created, not overwritten: a nil base makes
		// CompareAndSet require absence, so a value that appeared since the
		// read loses instead of being clobbered.
		var base []byte
		if found {
			base = raw
		}
		write, err := s.prepareWrite(writeUpdate, key, redisKey, base, next, current.Version+1, oldEntries)
		if err != nil {
			return Versioned[T]{}, false, err
		}
		// settle also covers a lost reply: it checks this write's token and
		// resends only when the key proves the command has not run, so a
		// reply that went missing is neither applied twice nor mistaken for a
		// lost race.
		result, err := s.settleWithBudget(ctx, write, false, &remaining)
		if result == outcomeFailed {
			return Versioned[T]{}, false, err
		}
		CountCompareAndSet(s.cfg.Prefix, result == outcomeApplied)
		if result == outcomeApplied {
			return Versioned[T]{Value: next, Version: write.version}, true, nil
		}
		if remaining == 0 {
			break
		}
		// Lost the race. Back off, then re-read: the backoff exists so the
		// writer that won takes its turn, and the value CompareAndSet handed
		// back is the state from BEFORE that turn. Re-applying mutate to it
		// loses again whenever anyone wrote during the backoff, so under steady
		// contention every retry was spent on a compare that could not pass
		// and the caller got ErrConflict. The extra GET is
		// paid only after a lost compare-and-set.
		s.backoff(attempt)
		raw, current, found, err = s.readRaw(ctx, redisKey)
		if err != nil {
			return Versioned[T]{}, false, err
		}
	}
	CountConflict(s.cfg.Prefix)
	return Versioned[T]{}, false, fmt.Errorf("%w: %s after %d attempts", ErrConflict, redisKey, s.cfg.MaxAttempts)
}

// resumeUpdate finishes an Update whose outcome an earlier call left open.
// done reports that the earlier write landed and result is what it wrote;
// done false with a nil error means it provably did not, and the caller
// performs the update afresh.
func (s *RedisStore[K, T]) resumeUpdate(ctx context.Context, write *pendingWrite, mutate Mutate[T], remaining *int) (result Versioned[T], done bool, err error) {
	if write.kind != writeUpdate {
		return Versioned[T]{}, false, tokenMismatch(write, "the earlier write was not an Update")
	}
	// mutate is pure, so the same update from the same base yields the same
	// bytes; anything else is a different write carrying this token.
	var base Versioned[T]
	found := write.base != nil
	if found {
		if base, err = s.decodeEnvelope(write.base); err != nil {
			return Versioned[T]{}, false, err
		}
	}
	next, save, err := mutate(base.Value, found)
	if err != nil {
		return Versioned[T]{}, false, err
	}
	if !save {
		return Versioned[T]{}, false, tokenMismatch(write, "mutate no longer saves")
	}
	same, err := s.sameWrite(write, next)
	if err != nil {
		return Versioned[T]{}, false, err
	}
	if !same {
		return Versioned[T]{}, false, tokenMismatch(write, "mutate yields a different value from the same base")
	}
	settled, err := s.settleWithBudget(ctx, write, true, remaining)
	switch settled {
	case outcomeApplied:
		CountCompareAndSet(s.cfg.Prefix, true)
		return Versioned[T]{Value: next, Version: write.version}, true, nil
	case outcomeLost:
		CountCompareAndSet(s.cfg.Prefix, false)
		return Versioned[T]{}, false, nil
	default:
		return Versioned[T]{}, false, err
	}
}

func (s *RedisStore[K, T]) Create(ctx context.Context, key K, value T) (Versioned[T], bool, error) {
	redisKey, err := s.key(key)
	if err != nil {
		return Versioned[T]{}, false, err
	}
	write := resumedWrite(ctx, redisKey)
	resumed := write != nil
	if resumed {
		if write.kind != writeCreate {
			return Versioned[T]{}, false, tokenMismatch(write, "the earlier write was not a Create")
		}
		same, err := s.sameWrite(write, value)
		if err != nil {
			return Versioned[T]{}, false, err
		}
		if !same {
			return Versioned[T]{}, false, tokenMismatch(write, "Create retried with a different value")
		}
	} else if write, err = s.prepareWrite(writeCreate, key, redisKey, nil, value, 1, nil); err != nil {
		return Versioned[T]{}, false, err
	}
	// A lost reply is settled by the token: a Create that landed is reported
	// created, not "already taken by someone".
	switch settled, err := s.settle(ctx, write, resumed); settled {
	case outcomeApplied:
		return Versioned[T]{Value: value, Version: 1}, true, nil
	case outcomeLost:
		return Versioned[T]{}, false, nil
	default:
		return Versioned[T]{}, false, err
	}
}

func (s *RedisStore[K, T]) Delete(ctx context.Context, key K, expect Versioned[T]) error {
	return s.DeleteIf(ctx, key, expect, nil)
}

func (s *RedisStore[K, T]) DeleteIf(ctx context.Context, key K, expect Versioned[T], match func(T) bool) error {
	redisKey, err := s.key(key)
	if err != nil {
		return err
	}
	if write := resumedWrite(ctx, redisKey); write != nil {
		if write.kind != writeDelete {
			return tokenMismatch(write, "the earlier write was not a Delete")
		}
		if write.version != expect.Version {
			return tokenMismatch(write, fmt.Sprintf("Delete retried holding version %d, the earlier one held %d", expect.Version, write.version))
		}
		return s.finishDelete(ctx, write, true)
	}
	raw, current, found, err := s.readRaw(ctx, redisKey)
	if err != nil {
		return err
	}
	if !found {
		if expect.Version == 0 {
			return nil
		}
		return fmt.Errorf("%w: %s is absent, caller held version %d", ErrVersionMismatch, redisKey, expect.Version)
	}
	if current.Version != expect.Version {
		return fmt.Errorf("%w: %s is at version %d, caller held %d", ErrVersionMismatch, redisKey, current.Version, expect.Version)
	}
	if match != nil && !match(current.Value) {
		return fmt.Errorf("%w: %s identity changed", ErrVersionMismatch, redisKey)
	}
	write := &pendingWrite{kind: writeDelete, key: redisKey, base: raw, version: current.Version, deleteKeys: []string{redisKey}}
	if s.cfg.Index != nil {
		// The set this value is in comes from the value itself when the index
		// is per owner, which is why the read above is needed before the
		// delete rather than only for the version compare.
		if indexKey := s.cfg.Index.indexKeyFor(current.Value); indexKey != "" {
			write.deleteMember = s.cfg.KeyOf(key)
			write.deleteKeys = append(write.deleteKeys, indexKey)
		}
	}
	if s.cfg.Join != nil {
		write.joinFence = s.cfg.Join.FenceKey
		write.join = joinChanges(s.cfg.Join.Entries(key, current.Value), nil)
	}
	return s.finishDelete(ctx, write, false)
}

// finishDelete settles a delete. A delete writes no token, so a lost reply is
// settled only when the key still holds the held bytes (resend) or has moved
// on from them (someone else wrote: version mismatch); an absent key does not
// say who deleted it, and stays unknown.
func (s *RedisStore[K, T]) finishDelete(ctx context.Context, write *pendingWrite, resumed bool) error {
	settled, err := s.settle(ctx, write, resumed)
	switch settled {
	case outcomeApplied:
		return nil
	case outcomeLost:
		return fmt.Errorf("%w: %s changed during delete", ErrVersionMismatch, write.key)
	default:
		return err
	}
}

const deleteIfScript = `
if redis.call("GET", KEYS[1]) ~= ARGV[1] then return 0 end
redis.call("DEL", KEYS[1])
if KEYS[2] then redis.call("ZREM", KEYS[2], ARGV[2]) end
return 1
`

func (s *RedisStore[K, T]) backoff(attempt int) {
	RetryBackoff(attempt, s.cfg.RetryBackoff, s.cfg.Sleep)
}

func (s *RedisStore[K, T]) decodeEnvelope(raw []byte) (Versioned[T], error) {
	header, err := parseEnvelope(raw)
	if err != nil {
		return Versioned[T]{}, err
	}
	value, err := s.cfg.Codec.Decode(header.payload)
	if err != nil {
		// The codec's own error is kept as the cause; what is added is the
		// classification, so a caller does not have to guess from the text.
		return Versioned[T]{}, fmt.Errorf("%w: %v", ErrMalformedRecord, err)
	}
	return Versioned[T]{Value: value, Version: header.version}, nil
}

func isRedisMiss(err error) bool {
	return errors.Is(err, fredis.ErrNil)
}

var _ Store[string, int] = (*RedisStore[string, int])(nil)

// IndexDefer pushes an existing index entry's score forward without touching
// the value. It reports whether the entry was there to move.
//
// It exists for the one case a value-based update cannot serve: a record that
// cannot be DECODED still has an index entry, and that entry sorts to the
// front of every page until something moves it. Removing it would hide a real
// record that somebody has to look at; rewriting the value is impossible,
// because the value is what cannot be read. Moving the entry is the only
// action left that neither loses it nor lets it block the queue.
//
// Deferring an entry that is not in the set does NOT create one: the index is
// a view of records that exist, and a caller that defers something absent is
// telling you the two have already diverged.
func (s *RedisStore[K, T]) IndexDefer(ctx context.Context, key K, score float64) (bool, error) {
	if s.cfg.Index == nil {
		return false, fmt.Errorf("versionstore: this store has no index")
	}
	if s.cfg.Index.KeyOf != nil {
		return false, fmt.Errorf("versionstore: this store indexes per owner; name the set with IndexDeferIn")
	}
	return s.IndexDeferIn(ctx, s.cfg.Index.Key, key, score)
}

// IndexDeferIn is IndexDefer against a named index set.
func (s *RedisStore[K, T]) IndexDeferIn(ctx context.Context, indexKey string, key K, score float64) (bool, error) {
	if s.cfg.Index == nil {
		return false, fmt.Errorf("versionstore: this store has no index")
	}
	if strings.TrimSpace(indexKey) == "" {
		return false, fmt.Errorf("versionstore: index key is empty")
	}
	member := s.cfg.KeyOf(key)
	if member == "" {
		return false, ErrKeyEmpty
	}
	raw, err := s.client.Eval(ctx, indexDeferScript, []string{indexKey}, member, strconv.FormatFloat(score, 'f', -1, 64))
	if err != nil {
		return false, err
	}
	moved, _ := raw.(int64)
	return moved == 1, nil
}

// ZADD XX is the whole point: update the score of a member that is there,
// and add nothing if it is not.
const indexDeferScript = `
if redis.call("ZSCORE", KEYS[1], ARGV[1]) == false then
  return 0
end
redis.call("ZADD", KEYS[1], ARGV[2], ARGV[1])
return 1
`
