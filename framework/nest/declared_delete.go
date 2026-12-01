package nest

import (
	"context"
	"fmt"

	"github.com/tjbdwanghaibo/roost-core/framework/entity"
	"github.com/tjbdwanghaibo/roost-core/framework/internal/entitypermit"
)

var declaredDeleteHandler = NewHandlerName("__nest_declared_entity_delete")

type declaredDeleteAccess interface {
	RegisterDeclaredDeleteDispatcher(entitypermit.Token, entity.DeclaredDeleteDispatcher) (func(), error)
	Destroy(context.Context, entity.IThreadSafeEntity, entity.EntityDestroyReason, bool) error
}

type declaredDeleteRequest struct {
	value  entity.IThreadSafeEntity
	reason entity.EntityDestroyReason
}

func (mgr *NestMgr) registerDeclaredDeleteHandler() {
	if mgr.committer == nil {
		return
	}
	access, ok := mgr.getter.(declaredDeleteAccess)
	if !ok {
		return
	}
	if _, exists := mgr.handlers[declaredDeleteHandler]; exists {
		panic("nest: reserved declared deletion handler was registered by application")
	}
	mgr.handlers[declaredDeleteHandler] = handlerEntry{
		meta: HandlerMeta{Rollback: RollbackUndo, Durability: DurabilityStrict},
		handler: func(es []entity.IThreadSafeEntity, params []any, _ ...HandlerOption) (any, error) {
			if len(es) != 1 || len(params) != 1 {
				return nil, ErrInvalidMessage
			}
			request, ok := params[0].(declaredDeleteRequest)
			if !ok || es[0] != request.value {
				return nil, entity.ErrEntityNotManaged
			}
			return nil, access.Destroy(context.Background(), es[0], request.reason, true)
		},
	}
}

// bindDeclaredDeleteDispatcher 在 Start 的生命周期锁内调用。业务发起删档时复用当前事务；
// 外部 lifecycle 调用走正式消息，I/O 阶段先准备全部成员，拿写门后才进入这个 strict handler。
func (mgr *NestMgr) bindDeclaredDeleteDispatcher() error {
	// 只读/观察 Nest 可以与业务 Nest 共用 Manager；它没有持久提交器，不拥有删除入口。
	if mgr.committer == nil {
		return nil
	}
	access, ok := mgr.getter.(declaredDeleteAccess)
	if !ok {
		return nil
	}
	unregister, err := access.RegisterDeclaredDeleteDispatcher(entitypermit.System(), func(ctx context.Context, value entity.IThreadSafeEntity, reason entity.EntityDestroyReason) (bool, error) {
		if CurrentRollbackTx() != nil {
			return false, nil
		}
		if entity.CurrentGuardScope() != nil {
			return true, fmt.Errorf("%w: declared deletion cannot wait while an Entity Guard is held", ErrSyncInHandler)
		}
		_, err := mgr.RequestSettled(ctx, declaredDeleteHandler, value.ID(), Params{declaredDeleteRequest{value: value, reason: reason}})
		return true, err
	})
	if err != nil {
		return err
	}
	mgr.unbindDeclaredDelete = unregister
	return nil
}
