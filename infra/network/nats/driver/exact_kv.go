package driver

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	gojs "github.com/nats-io/nats.go/jetstream"
	fnats "github.com/tjbdwanghaibo/roost-core/infra/network/nats"
)

var exactBucket = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

// ExactKeyValue 只 create 或读取，不 update、删除或重建任何流。CreateKeyValue 在部分旧桶上会
// 自动修正 discard / direct，不能用于有未完成交付义务的桶；这里直接用不更新的 CreateStream。
func (c *JetStreamLogClient) ExactKeyValue(ctx context.Context, cfg fnats.LogKVConfig) (fnats.LogKV, error) {
	if err := c.admit(); err != nil {
		return nil, err
	}
	if !exactBucket.MatchString(cfg.Bucket) || cfg.Replicas < 1 || cfg.Replicas > 5 || cfg.History < 1 || cfg.History > 64 || cfg.MaxAge != 0 || cfg.LimitMarkerTTL != 0 || cfg.MaxBytes <= 0 || cfg.MaxValueSize <= 0 || cfg.MaxBytes < int64(cfg.MaxValueSize) {
		return nil, errors.New("nats log: exact KV requires valid bucket, positive capacity, revision history and replicas, with no expiry")
	}
	want := gojs.StreamConfig{Name: "KV_" + cfg.Bucket, Subjects: []string{"$KV." + cfg.Bucket + ".>"},
		Storage: gojs.FileStorage, Replicas: cfg.Replicas, Retention: gojs.LimitsPolicy, Discard: gojs.DiscardNew,
		MaxBytes: cfg.MaxBytes, MaxMsgSize: cfg.MaxValueSize, MaxMsgs: -1, MaxMsgsPerSubject: int64(cfg.History),
		MaxConsumers: -1, Duplicates: 2 * time.Minute, AllowDirect: true, AllowRollup: true, DenyDelete: true}
	stream, err := c.js.Stream(ctx, want.Name)
	if errors.Is(err, gojs.ErrStreamNotFound) {
		stream, err = c.js.CreateStream(ctx, want)
		if errors.Is(err, gojs.ErrStreamNameAlreadyInUse) { // concurrent create; inspect the winner, never change it
			stream, err = c.js.Stream(ctx, want.Name)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("open exact KV %s: %w", cfg.Bucket, c.client.wrapError(err))
	}
	info, err := stream.Info(ctx)
	if err != nil {
		return nil, c.client.wrapError(err)
	}
	if !exactKVMatches(info.Config, want) {
		return nil, fmt.Errorf("nats log: KV %s has incompatible retention, limits, replication or subject routing; left unchanged", cfg.Bucket)
	}
	kv, err := c.js.KeyValue(ctx, cfg.Bucket)
	if err != nil {
		return nil, c.client.wrapError(err)
	}
	return &logKV{kv: kv, client: c.client}, nil
}

func exactKVMatches(got, want gojs.StreamConfig) bool {
	return got.Name == want.Name && slices.Equal(got.Subjects, want.Subjects) && got.Storage == gojs.FileStorage &&
		got.Replicas == want.Replicas && got.Retention == gojs.LimitsPolicy && got.Discard == gojs.DiscardNew && !got.DiscardNewPerSubject &&
		got.MaxBytes == want.MaxBytes && got.MaxMsgSize == want.MaxMsgSize && got.MaxMsgsPerSubject == want.MaxMsgsPerSubject &&
		got.MaxMsgs == -1 && got.MaxAge == 0 && !got.AllowMsgTTL && got.SubjectDeleteMarkerTTL == 0 && !got.NoAck && !got.Sealed &&
		got.DenyDelete && got.AllowDirect && got.PersistMode == gojs.DefaultPersistMode && got.Mirror == nil && len(got.Sources) == 0 &&
		got.SubjectTransform == nil && got.RePublish == nil && !got.AllowMsgCounter && !got.AllowMsgSchedules
}

var _ fnats.ExactLogKVProvider = (*JetStreamLogClient)(nil)
