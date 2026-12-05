package delivery

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	gonats "github.com/nats-io/nats.go"
	gojs "github.com/nats-io/nats.go/jetstream"
	fnats "github.com/tjbdwanghaibo/roost-core/infra/network/nats"
)

// NewJetStreamStore opens or creates a dedicated exact-policy bucket, never
// updates an incompatible bucket and never falls back to an in-memory store.
// The deployment must place the three File replicas in independent failure
// domains, and protect against out-of-band writes, purges and reconfiguration.
// History 1 compacts only overwritten versions of THAT room; MaxBytes plus
// DiscardNew prevents other rooms or their permanent tombstones being evicted.
func NewJetStreamStore(ctx context.Context, log fnats.JetStreamLog, bucket string) (Store, error) {
	return openJetStreamStore(ctx, log, fnats.LogKVConfig{
		Bucket: bucket, Replicas: 3, History: 1, MaxValueSize: maxStoreValueBytes, MaxBytes: 1 << 30,
	})
}

// The private constructor also lets integration tests fill a small R3 bucket
// to its actual server-side byte limit, rather than mocking quota enforcement.
func openJetStreamStore(ctx context.Context, log fnats.JetStreamLog, cfg fnats.LogKVConfig) (Store, error) {
	if ctx == nil || cfg.Bucket == "" {
		return nil, ErrStoreInvalid
	}
	provider, ok := log.(fnats.ExactLogKVProvider)
	if !ok {
		return nil, fmt.Errorf("delivery store requires ExactKeyValue: %w", fnats.ErrLogUnsupportedServer)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	kv, err := provider.ExactKeyValue(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("delivery store: open exact File/R3 bucket: %w", err)
	}
	if kv == nil {
		return nil, errors.New("delivery store: exact bucket returned no handle")
	}
	return roomStore{&jsStoreCAS{log: log, kv: kv, bucket: cfg.Bucket}}, nil
}

type jsStoreCAS struct {
	log    fnats.JetStreamLog
	kv     fnats.LogKV
	bucket string
}

// Encode each arbitrary incarnation as ONE KV subject token (including room
// names containing periods, wildcard characters, slashes or non-ASCII bytes).
func storeKVKey(key string) string { return base64.RawURLEncoding.EncodeToString([]byte(key)) }

func (s *jsStoreCAS) load(ctx context.Context, key string) ([]byte, uint64, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	subject := "$KV." + s.bucket + "." + storeKVKey(key)
	// KV.Get can read a lagging replica. An idempotent open and especially a
	// lost-reply reconciliation must read the stream leader, not direct get.
	msg, err := s.log.LastMsg(ctx, "KV_"+s.bucket, subject)
	if errors.Is(err, fnats.ErrLogNotFound) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	if msg.Subject != subject || msg.Seq == 0 {
		return nil, 0, ErrStoreCorrupt
	}
	return msg.Data, msg.Seq, nil
}

func (s *jsStoreCAS) swap(ctx context.Context, key string, seq uint64, value []byte) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err // no call dispatched
	}
	// Update(expected=0) is create-only. Unlike KV.Create, it cannot treat a
	// KV delete marker as permission to resurrect a previously occupied key.
	next, err := s.kv.Update(ctx, storeKVKey(key), value, seq)
	switch {
	case err == nil && next > seq:
		return nil
	case err == nil:
		return fmt.Errorf("%w: invalid JetStream publish acknowledgement", ErrStoreOutcomeUnknown)
	case errors.Is(err, fnats.ErrLogKVConflict):
		return fmt.Errorf("%w: %w", ErrStoreConflict, err)
	case errors.Is(err, gonats.ErrMaxPayload): // rejected locally before sending
		return fmt.Errorf("%w: %w", ErrStoreCapacity, err)
	}
	var api *gojs.APIError
	if errors.As(err, &api) && (api.ErrorCode == 10054 || api.ErrorCode == 10077) {
		// Server-side max message size or DiscardNew storage limit.
		return fmt.Errorf("%w: %w", ErrStoreCapacity, err)
	}
	// KV may report a plain timeout / disconnect after persisting. Never
	// translate that into a definite rejection, auto-rebase or compensate it.
	return fmt.Errorf("%w: %w", ErrStoreOutcomeUnknown, err)
}
