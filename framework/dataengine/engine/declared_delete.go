package engine

import (
	"context"
	"fmt"

	"github.com/tjbdwanghaibo/roost-core/framework/entity"
	"github.com/tjbdwanghaibo/roost-core/framework/internal/entitypermit"
	corenest "github.com/tjbdwanghaibo/roost-core/framework/nest"
)

// deferDeclaredDelete 把固定伴生视为一个删除聚合：所有独立 DAO / Remote tombstone
// 进入同一笔事务。先检查完整成员和权限，再登记；半途失败会污染整笔事务，不能吞错后提交一半。
func (runtime *Runtime) deferDeclaredDelete(tx *corenest.RollbackTx, principal entity.IThreadSafeEntity, reason entity.EntityDestroyReason) (admission entity.DeleteAdmission, err error) {
	defer func() {
		if err != nil {
			tx.FailPreparation(entitypermit.System(), err)
		}
	}()
	if tx.RemoteDeleteRequested(principal.ID()) {
		return entity.DeleteAdmissionDeferred, nil
	}
	scope := entity.CurrentGuardScope()
	if scope == nil || !scope.Guard().GuardedEntity(principal) || !entity.DeclaredCompanionsReady(principal) {
		return entity.DeleteAdmissionImmediate, fmt.Errorf("dataengine delete: declared aggregate %d must be prepared and locked by Nest", principal.ID())
	}
	members := make([]entity.IThreadSafeEntity, 0, 1+len(entity.DeclaredCompanionIDs(principal.ID())))
	for _, id := range entity.DeclaredCompanionIDs(principal.ID()) {
		child := runtime.access.Manager().Get(id)
		if child == nil || !scope.Guard().GuardedEntity(child) {
			return entity.DeleteAdmissionImmediate, fmt.Errorf("dataengine delete: declared companion %d is missing or not guarded", id)
		}
		members = append(members, child)
	}
	members = append(members, principal)
	for _, member := range members {
		if entity.IsEntityKindRemoteManaged(member.GetEntityKind()) {
			if !corenest.CurrentRemoteWriteBatchContains(member.ID()) {
				return entity.DeleteAdmissionImmediate, fmt.Errorf("%w: declared remote delete target %d was not prepared", corenest.ErrDurableRemoteWriteUnsupported, member.ID())
			}
		} else if _, ok := member.(entityDeletePreparer); member.AutoPersist() && !ok {
			return entity.DeleteAdmissionImmediate, fmt.Errorf("dataengine delete: declared member %d has no generated delete preparer", member.ID())
		}
	}
	for _, member := range members {
		if _, err = tx.RequestEntityDelete(member.ID()); err != nil {
			return entity.DeleteAdmissionImmediate, err
		}
		if member.AutoPersist() && !entity.IsEntityKindRemoteManaged(member.GetEntityKind()) {
			if err = member.(entityDeletePreparer).PrepareDelete(tx); err != nil {
				return entity.DeleteAdmissionImmediate, err
			}
		}
	}
	tx.AfterAdmission(func() {
		// 已接受的删除不再受原请求取消影响。先移除子实体再移除主体，身份同时结束；
		// WithPersistedDeleted 表明这里只是已持久 tombstone 的内存收尾。
		ctx := entity.WithPersistedDeleted(entitypermit.System(), entity.WithResidentRelease(context.Background()))
		for _, member := range members {
			if err := runtime.access.Destroy(ctx, member, reason, false); err != nil {
				runtime.fail(fmt.Errorf("dataengine delete: finalize declared member %d: %w", member.ID(), err))
			}
		}
	})
	return entity.DeleteAdmissionDeferred, nil
}
