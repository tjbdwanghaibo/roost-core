package dataengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/tjbdwanghaibo/roost-core/framework/entity"
)

// LocalViewTopic 是框架内部的可靠 effect；沿用 WAL/outbox，但不作为业务事件发到 effects 流。
const LocalViewTopic = "_roost.local_views"

var ErrLocalViewPublisherRequired = errors.New("dataengine: local DAO views require the Mirror publication capability")

// LocalViewChange 属于一条普通 DAO mutation。版本沿用 DAO 持久版本，重启不归零；
// scope 已包含集合与视图名，因此同 Entity 的不同 DAO 不共用版本计数。
// 它没有 Remote 写许可：普通 Entity 仍由本地 Guard 与既有持久化契约管理。
type LocalViewChange struct {
	Document      DocumentKey
	Version       uint64
	Snapshots     []entity.RemoteSnapshotRecord
	Invalidations []entity.RemoteSnapshotKey
}

// LocalViewPublisher 的 Stage 在调用方 Mongo 事务内写权威视图；Publish 仅由 outbox
// 在事务落地之后调用。读取接口不暴露这项基础设施能力。
type LocalViewPublisher interface {
	StageLocalViews(context.Context, LocalViewChange) error
	PublishLocalViews(context.Context, LocalViewChange) error
}

// FreezeLocalViews 在 Entity 锁内冻结最终视图。没有匹配字段时不生成 effect，不推进该 scope。
func FreezeLocalViews(dao any, mutation Mutation) (Effect, bool, error) {
	provider, ok := dao.(entity.RemoteDAOViewProvider)
	if !ok || mutation.Remote != nil {
		return Effect{}, false, nil
	}
	meta := entity.ResolveEntityID(mutation.Key.ID)
	if meta.FullID != mutation.Key.ID || meta.Kind == entity.EntityKindNone {
		return Effect{}, false, fmt.Errorf("dataengine: DAO view has invalid entity ID %d", mutation.Key.ID)
	}
	if entity.GetEntityKindRemotePolicy(meta.Kind).RemoteManaged() {
		// Managed 视图由实体的 RemotePrepareWrite 汇总并绑定权威版本；
		// 不在 DAO 的普通 mutation 准备入口再生成一次本地发布。
		return Effect{}, false, nil
	}
	if err := entity.CheckRemoteSnapshotsEnabled(meta.Kind); err != nil {
		return Effect{}, false, err
	}
	change := LocalViewChange{Document: mutation.Key, Version: mutation.NextVersion}
	if mutation.Kind == MutationDelete {
		change.Invalidations = entity.RemoteDAOViewKeys(provider, mutation.Key.ID, meta.Kind)
	} else {
		var err error
		change.Snapshots, err = provider.BuildRemoteViews(mutation.Key.ID, meta.Kind, mutation.Mask)
		if err != nil {
			return Effect{}, false, err
		}
		for i := range change.Snapshots {
			snapshot := &change.Snapshots[i]
			snapshot.BaseVersion, snapshot.StateVersion = mutation.ExpectedVersion, mutation.NextVersion
			// Local 没有所有权迁移代际。版本由持久 DAO 单调推进；1 明确表示这条本地权威身份。
			snapshot.MarkerEpoch, snapshot.RouteEpoch = 1, 1
		}
	}
	if len(change.Snapshots)+len(change.Invalidations) == 0 {
		return Effect{}, false, nil
	}
	if err := change.Validate(); err != nil {
		return Effect{}, false, err
	}
	payload, err := json.Marshal(change)
	return Effect{Topic: LocalViewTopic, Key: fmt.Sprint(mutation.Key.ID), Payload: payload}, true, err
}

func DecodeLocalViews(payload []byte) (LocalViewChange, error) {
	var change LocalViewChange
	if err := json.Unmarshal(payload, &change); err != nil {
		return change, fmt.Errorf("dataengine: decode local DAO views: %w", err)
	}
	return change, change.Validate()
}

func (change LocalViewChange) Validate() error {
	if change.Document.ID == 0 || change.Document.Resource == "" || change.Version == 0 || len(change.Snapshots)+len(change.Invalidations) == 0 {
		return errors.New("dataengine: invalid local DAO view change")
	}
	seen := make(map[entity.RemoteSnapshotKey]struct{}, len(change.Snapshots)+len(change.Invalidations))
	checkKey := func(key entity.RemoteSnapshotKey) error {
		if !key.Valid() || key.EntityID != change.Document.ID || key.Scope == 0 {
			return errors.New("dataengine: local DAO view identity mismatch")
		}
		if _, ok := seen[key]; ok {
			return errors.New("dataengine: duplicate local DAO view scope")
		}
		seen[key] = struct{}{}
		return nil
	}
	for _, snapshot := range change.Snapshots {
		if err := checkKey(snapshot.Key); err != nil {
			return err
		}
		if snapshot.StateVersion != change.Version || snapshot.MarkerEpoch != 1 || snapshot.RouteEpoch != 1 || !snapshot.Full || snapshot.Schema == 0 || snapshot.Codec == 0 || len(snapshot.Data) == 0 || snapshot.Checksum != entity.RemoteSnapshotChecksum(snapshot.Data) {
			return errors.New("dataengine: invalid local DAO view snapshot")
		}
	}
	for _, key := range change.Invalidations {
		if err := checkKey(key); err != nil {
			return err
		}
	}
	return nil
}

// validateLocalViewEffect 保证内部 effect 与同记录的 DAO mutation 相连，不能脱离权威写独立发布。
func validateLocalViewEffect(effect Effect, mutations []Mutation) error {
	change, err := DecodeLocalViews(effect.Payload)
	if err != nil {
		return err
	}
	for _, mutation := range mutations {
		if mutation.Key == change.Document && mutation.Remote == nil && mutation.NextVersion == change.Version {
			if (mutation.Kind == MutationDelete) != (len(change.Invalidations) > 0) || (mutation.Kind == MutationDelete && len(change.Snapshots) > 0) {
				return errors.New("dataengine: local DAO view deletion mismatch")
			}
			return nil
		}
	}
	return errors.New("dataengine: local DAO views have no matching mutation")
}
