package versionstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"strings"

	fetcd "github.com/tjbdwanghaibo/roost-core/infra/network/etcd"
)

// NewEtcdStore 构造无租约的单键版本存储。prefix 原样使用（含分隔符），调用方保证独占。
// 与 Redis 共用信封、写令牌历史、Resume 和 judge；持久化原语是 etcd 的单个 If/Then 事务。
func NewEtcdStore[K comparable, T any](client fetcd.IEtcd, prefix string, keyOf KeyFunc[K], codec Codec[T]) (Store[K, T], error) {
	if client == nil || strings.TrimSpace(prefix) == "" || keyOf == nil {
		return nil, fmt.Errorf("versionstore: etcd client, key prefix and key func are required")
	}
	if codec == nil {
		return nil, ErrCodecNil
	}
	return &etcdStore[K, T]{client: client, prefix: prefix, keyOf: keyOf, codec: codec}, nil
}

type etcdStore[K comparable, T any] struct {
	client fetcd.IEtcd
	prefix string
	keyOf  KeyFunc[K]
	codec  Codec[T]
}

func (s *etcdStore[K, T]) key(k K) (string, error) {
	id := s.keyOf(k)
	if id == "" {
		return "", ErrKeyEmpty
	}
	return s.prefix + id, nil
}

func (s *etcdStore[K, T]) raw(ctx context.Context, key string) ([]byte, error) {
	kv, err := s.client.Get(ctx, key)
	if errors.Is(err, fetcd.ErrKeyNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if kv == nil {
		return nil, fmt.Errorf("versionstore: etcd returned no KV for %q without ErrKeyNotFound", key)
	}
	return []byte(kv.Value), nil
}

func (s *etcdStore[K, T]) decode(raw []byte) (Versioned[T], envelopeHeader, error) {
	if raw == nil {
		return Versioned[T]{}, envelopeHeader{}, nil
	}
	header, err := parseEnvelope(raw)
	if err != nil {
		return Versioned[T]{}, header, err
	}
	v, err := s.codec.Decode(header.payload)
	if err != nil {
		return Versioned[T]{}, header, fmt.Errorf("%w: %v", ErrMalformedRecord, err)
	}
	return Versioned[T]{Value: v, Version: header.version}, header, nil
}

func (s *etcdStore[K, T]) Get(ctx context.Context, k K) (Versioned[T], bool, error) {
	key, err := s.key(k)
	if err != nil {
		return Versioned[T]{}, false, err
	}
	raw, err := s.raw(ctx, key)
	if err != nil {
		return Versioned[T]{}, false, err
	}
	v, _, err := s.decode(raw)
	return v, raw != nil && err == nil, err
}

func (s *etcdStore[K, T]) Update(ctx context.Context, k K, mutate Mutate[T]) (Versioned[T], bool, error) {
	if mutate == nil {
		return Versioned[T]{}, false, errors.New("versionstore: mutate is nil")
	}
	return s.change(ctx, k, writeUpdate, 0, mutate)
}

func (s *etcdStore[K, T]) Create(ctx context.Context, k K, value T) (Versioned[T], bool, error) {
	return s.change(ctx, k, writeCreate, 0, func(T, bool) (T, bool, error) { return value, true, nil })
}

func (s *etcdStore[K, T]) Delete(ctx context.Context, k K, expect Versioned[T]) error {
	_, _, err := s.change(ctx, k, writeDelete, expect.Version, nil)
	return err
}

func (s *etcdStore[K, T]) change(ctx context.Context, k K, kind writeKind, expect uint64, mutate Mutate[T]) (Versioned[T], bool, error) {
	key, err := s.key(k)
	if err != nil {
		return Versioned[T]{}, false, err
	}
	prior := resumedWrite(ctx, key)
	if prior != nil && (prior.kind != kind || (kind == writeDelete && prior.version != expect)) {
		return Versioned[T]{}, false, tokenMismatch(prior, "different operation or held version")
	}
	remaining := DefaultMaxAttempts
	for attempt := 0; remaining > 0; attempt++ {
		var base []byte
		if prior != nil {
			base = prior.base // 同一 mutate 必须从旧基准得到同一 payload，不把变更叠在自己的结果上。
		} else if kind != writeCreate {
			base, err = s.raw(ctx, key)
			if err != nil {
				return Versioned[T]{}, false, err
			}
		}
		current, header, err := s.decode(base)
		if err != nil {
			return Versioned[T]{}, false, err
		}
		write := &pendingWrite{key: key, kind: kind, base: base, version: current.Version}
		var next T
		if kind == writeDelete {
			if expect != current.Version {
				return Versioned[T]{}, false, fmt.Errorf("%w: %s is at %d, caller held %d", ErrVersionMismatch, key, current.Version, expect)
			}
			if base == nil {
				return Versioned[T]{}, false, nil
			}
		} else {
			var save bool
			next, save, err = mutate(current.Value, base != nil)
			if err != nil {
				return Versioned[T]{}, false, err
			}
			if !save {
				if prior != nil {
					return Versioned[T]{}, false, tokenMismatch(prior, "mutate no longer saves")
				}
				return current, false, nil
			}
			payload, err := s.codec.Encode(next)
			if err != nil {
				return Versioned[T]{}, false, err
			}
			if prior == nil {
				if write.version == math.MaxUint64 {
					return Versioned[T]{}, false, fmt.Errorf("%w: %s has exhausted its version", ErrMalformedRecord, key)
				}
				write.version++
				write.token = newWriteToken()
				write.next = buildEnvelope(payload, write.version, write.token, header.tokens, DefaultWriteTokenHistory)
			} else if original, err := parseEnvelope(prior.next); err != nil || !bytes.Equal(original.payload, payload) {
				return Versioned[T]{}, false, tokenMismatch(prior, "different payload from the same base")
			}
		}
		if prior != nil {
			write = prior
		}
		ok, err := s.settle(ctx, write, prior != nil, &remaining)
		if err != nil {
			return Versioned[T]{}, false, err
		}
		if kind == writeUpdate {
			CountCompareAndSet(s.prefix, ok)
		}
		if ok {
			return Versioned[T]{Value: next, Version: write.version}, true, nil
		}
		switch kind {
		case writeCreate:
			return Versioned[T]{}, false, nil
		case writeDelete:
			return Versioned[T]{}, false, fmt.Errorf("%w: %s changed during delete", ErrVersionMismatch, key)
		}
		prior = nil // 确知不是自己的写才允许重读并重新计算。
		if remaining > 0 {
			RetryBackoff(attempt, DefaultRetryBackoff, nil)
		}
	}
	CountConflict(s.prefix)
	return Versioned[T]{}, false, fmt.Errorf("%w: %s after %d attempts", ErrConflict, key, DefaultMaxAttempts)
}

// 比较和无租约写/删在同一事务。重发沿用整份原令牌和比较基准；重新计算与原样重发共用发送预算。
func (s *etcdStore[K, T]) settle(ctx context.Context, w *pendingWrite, ambiguous bool, remaining *int) (bool, error) {
	cmp := fetcd.Cmp{Key: w.key, Op: fetcd.CmpEqual, Target: fetcd.CmpVersion, Value: int64(0)}
	if w.base != nil {
		cmp.Target, cmp.Value = fetcd.CmpValue, string(w.base)
	}
	op := fetcd.Op{Type: fetcd.OpPut, Key: w.key, Value: string(w.next)}
	if w.kind == writeDelete {
		op.Type = fetcd.OpDelete
	}
	var cause error
	for {
		if ambiguous {
			raw, err := s.raw(ctx, w.key)
			if err == nil {
				switch judge(w, raw) {
				case verdictApplied:
					countUnknownOutcome(s.prefix, "applied")
					return true, nil
				case verdictLost:
					countUnknownOutcome(s.prefix, "lost")
					return false, nil
				case verdictUnproven:
					err = errors.New("etcd key history does not prove the write's outcome")
				case verdictNotRun:
					if *remaining <= 0 {
						err = errors.New("etcd resend budget exhausted")
					} else {
						err = ctx.Err()
					}
				}
			}
			if err != nil {
				countUnknownOutcome(s.prefix, "unresolved")
				return false, &UnknownOutcomeError{Key: w.key, Token: w.token, Err: errors.Join(cause, err), write: w}
			}
		}
		(*remaining)--
		resp, err := s.client.Txn(ctx, cmp, []fetcd.Op{op}, nil)
		if !ambiguous && errors.Is(err, fetcd.ErrClosed) {
			return false, err // driver refuses a closed client before sending the transaction.
		}
		if err == nil && resp == nil {
			err = errors.New("etcd transaction returned no response")
		}
		if err == nil {
			if resp.Succeeded || !ambiguous {
				if ambiguous {
					countUnknownOutcome(s.prefix, "applied")
				}
				return resp.Succeeded, nil
			}
			// 重发比较失败：有可能是原命令已落，不能当成普通竞争。
		} else {
			cause = err
		}
		ambiguous = true
	}
}
