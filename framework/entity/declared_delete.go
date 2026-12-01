package entity

import (
	"context"
	"errors"
	"fmt"

	"github.com/tjbdwanghaibo/roost-core/framework/internal/entitypermit"
)

var (
	ErrDeclaredCompanionDelete  = errors.New("entity: delete the principal instead of its declared companion")
	ErrDeclaredDeleteDispatcher = errors.New("entity: declared aggregate deletion requires its Nest dispatcher")
)

// DeclaredDeleteDispatcher 在 Entity 锁之前决定删除应进入新 Nest 事务还是沿用当前事务。
// handled=true 表示整个操作已交给它，EntityManager 不得继续单体删除。
type DeclaredDeleteDispatcher func(context.Context, IThreadSafeEntity, EntityDestroyReason) (handled bool, err error)

type declaredDeleteBinding struct {
	id       uint64
	dispatch DeclaredDeleteDispatcher
}

// RegisterDeclaredDeleteDispatcher 由服务的 Nest 在启动时安装，排空后注销。同一个 Manager
// 只能有一个聚合删除调度者，不能把正在服务的引擎替换为另一个引擎。
func (access *ManagerAccess) RegisterDeclaredDeleteDispatcher(permit entitypermit.Token, dispatch DeclaredDeleteDispatcher) (func(), error) {
	if !permit.Valid() || access == nil || access.manager == nil || dispatch == nil {
		return nil, ErrDeclaredDeleteDispatcher
	}
	m := access.manager
	m.hookMu.Lock()
	defer m.hookMu.Unlock()
	if m.declaredDelete.dispatch != nil {
		return nil, fmt.Errorf("%w: already registered", ErrDeclaredDeleteDispatcher)
	}
	m.nextHookID++
	id := m.nextHookID
	m.declaredDelete = declaredDeleteBinding{id: id, dispatch: dispatch}
	return func() {
		m.hookMu.Lock()
		defer m.hookMu.Unlock()
		if m.declaredDelete.id == id {
			m.declaredDelete = declaredDeleteBinding{}
		}
	}, nil
}

func (m *EntityManager) dispatchDeclaredDelete(ctx context.Context, value IThreadSafeEntity, reason EntityDestroyReason, deleteFromDB bool) (bool, error) {
	if !deleteFromDB {
		return false, nil
	}
	if IsDeclaredCompanion(value.GetEntityKind()) {
		return true, ErrDeclaredCompanionDelete
	}
	if len(DeclaredCompanionIDs(value.ID())) == 0 {
		return false, nil
	}
	m.hookMu.RLock()
	dispatch := m.declaredDelete.dispatch
	m.hookMu.RUnlock()
	if dispatch == nil {
		return true, ErrDeclaredDeleteDispatcher
	}
	return dispatch(ctx, value, reason)
}
