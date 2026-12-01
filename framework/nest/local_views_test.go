package nest

import (
	"context"
	"errors"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/framework/dataengine"
	"github.com/tjbdwanghaibo/roost-core/framework/entity"
)

// 230 专用于本包 local Mirror 事务测试，与伴生及 Remote 用例的 kind 分开。
const localMirrorKind entity.EntityKind = 230

type localMirrorParticipant struct {
	fakeMutationParticipant
	id    int64
	value []byte
}

func (p *localMirrorParticipant) PrepareMutation(change PersistChange) (dataengine.Mutation, error) {
	m, err := p.fakeMutationParticipant.PrepareMutation(change)
	m.Key.ID = p.id
	return m, err
}
func (*localMirrorParticipant) RemoteViewDefinitions(entity.EntityKind) []entity.RemoteDAOViewDefinition {
	return []entity.RemoteDAOViewDefinition{{Scope: 21, Schema: 22}}
}
func (p *localMirrorParticipant) BuildRemoteViews(id int64, kind entity.EntityKind, mask uint64) ([]entity.RemoteSnapshotRecord, error) {
	if mask&1 == 0 {
		return nil, nil
	}
	return []entity.RemoteSnapshotRecord{{Key: entity.RemoteSnapshotKey{EntityID: id, Kind: kind, Scope: 21}, Schema: 22, Codec: 1, Full: true, Data: p.value, Checksum: entity.RemoteSnapshotChecksum(p.value)}}, nil
}

func TestLocalViewsFreezeWithTransactionAndRollback(t *testing.T) {
	entity.MustRegisterEntityKindDefs(entity.EntityKindDef{Kind: localMirrorKind, Category: 1})
	id, err := entity.BuildEntityID(58001, localMirrorKind)
	if err != nil {
		t.Fatal(err)
	}
	for _, mask := range []uint64{1, 2} {
		p := &localMirrorParticipant{id: id, value: []byte("final")}
		p.tracker.SetVersion(41) // 模拟冷加载，视图版本沿用已持久 DAO，不从进程计数器开始。
		tx := NewRollbackTx(RollbackUndo)
		tx.durability = DurabilityStrict
		if err := tx.MarkPersist(p, mask); err != nil {
			t.Fatal(err)
		}
		record, err := tx.prepareCommitRecord()
		if err != nil {
			t.Fatal(err)
		}
		if mask == 2 {
			if len(record.Effects) != 0 {
				t.Fatal("unrelated field advanced view")
			}
		} else {
			if len(record.Effects) != 1 {
				t.Fatalf("effects=%d", len(record.Effects))
			}
			p.value[0] = 'X' // 提交记录已冻结，不随活 DAO 的后续内容变化。
			change, err := dataengine.DecodeLocalViews(record.Effects[0].Payload)
			if err != nil || change.Version != 42 || string(change.Snapshots[0].Data) != "final" {
				t.Fatalf("frozen=%+v err=%v", change, err)
			}
		}
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
		if len(tx.effects) != 0 || p.tracker.Version() != 41 {
			t.Fatal("rollback retained view work or advanced version")
		}
		if _, err := tx.prepareCommitRecord(); !errors.Is(err, ErrTransactionClosed) {
			t.Fatal("rolled back view transaction prepared again")
		}
	}
}

func TestLocalViewsDeleteInvalidatesEveryDeclaredScope(t *testing.T) {
	entity.MustRegisterEntityKindDefs(entity.EntityKindDef{Kind: localMirrorKind, Category: 1})
	id, _ := entity.BuildEntityID(58002, localMirrorKind)
	p := &localMirrorParticipant{id: id, value: []byte("unused")}
	p.tracker.SetVersion(42)
	tx := NewRollbackTx(RollbackUndo)
	tx.durability = DurabilityStrict
	if err := tx.MarkPersistDelete(p); err != nil {
		t.Fatal(err)
	}
	record, err := tx.prepareCommitRecord()
	if err != nil {
		t.Fatal(err)
	}
	if len(record.Effects) != 1 {
		t.Fatalf("effects=%d", len(record.Effects))
	}
	change, err := dataengine.DecodeLocalViews(record.Effects[0].Payload)
	if err != nil || change.Version != 43 || len(change.Snapshots) != 0 || len(change.Invalidations) != 1 || change.Invalidations[0].EntityID != id {
		t.Fatalf("delete=%+v err=%v", change, err)
	}
	if err := dataengine.ValidateCommitRecord(record); err != nil {
		t.Fatal(err)
	}
	record.Mutations = nil
	if err := dataengine.ValidateCommitRecord(record); err == nil {
		t.Fatal("view effect accepted without authority mutation")
	}
}

func TestLocalViewsPreserveDurability(t *testing.T) {
	entity.MustRegisterEntityKindDefs(entity.EntityKindDef{Kind: localMirrorKind, Category: 1})
	id, _ := entity.BuildEntityID(58003, localMirrorKind)
	for _, policy := range []DurabilityPolicy{DurabilityMemory, DurabilityAsync, DurabilityStrict, DurabilityPipelined} {
		t.Run(policy.String(), func(t *testing.T) {
			p := &localMirrorParticipant{id: id, value: []byte("view")}
			tx := NewRollbackTx(RollbackUndo)
			tx.durability = policy
			if err := tx.MarkPersist(p, 1); err != nil {
				t.Fatal(err)
			}
			if policy == DurabilityMemory {
				committer := &recordingCommitter{}
				err := tx.durableCommit(context.Background(), committer)
				if !errors.Is(err, ErrMemoryTransactionPersistentWrite) || !committer.record.Empty() || len(tx.effects) != 0 {
					t.Fatalf("memory err=%v record=%+v effects=%d", err, committer.record, len(tx.effects))
				}
			} else {
				record, err := tx.prepareCommitRecord()
				if err != nil || record.Durability != policy.Record() || len(record.Effects) != 1 {
					t.Fatalf("policy=%v record=%+v err=%v", policy, record, err)
				}
			}
			if tx.durability != policy {
				t.Fatalf("policy changed: %v -> %v", policy, tx.durability)
			}
		})
	}
}
