package entity

import (
	"context"
	"errors"
	"fmt"

	"github.com/tjbdwanghaibo/roost-core/framework/internal/entitypermit"
	"github.com/tjbdwanghaibo/roost-core/infra/base/fctx"
)

// createDeclaredLocalCompanions 与主体共用当前创建事务。managed 伴生需要先取得远端写门，
// 留到下一次声明目标的 I/O 准备阶段；不能在已持有主体锁的创建 handler 中补做网络等待。
func (m *EntityManager) createDeclaredLocalCompanions(scope *GuardScope, principal IThreadSafeEntity) error {
	var created []IThreadSafeEntity
	for _, id := range DeclaredCompanionIDs(principal.ID()) {
		kind := GetEntityKindFromID(id)
		if IsEntityKindRemoteManaged(kind) {
			continue
		}
		child, err := m.CreateInScope(scope, &EntityCreateParam{IsCreate: true, Kind: kind, Id: id, CompanionOf: principal.ID()})
		if err != nil {
			for _, previous := range created {
				m.revokeCreated(scope.guard, previous)
			}
			return fmt.Errorf("entity: create declared companion %d: %w", id, err)
		}
		created = append(created, child)
	}
	return nil
}

// DeclaredCompanionsReady 只检查内存中的固定关系，供 Nest 在业务执行前判断是否需要 I/O 准备。
// 不等待、不加载，不将“ID 可以计算”当成“实例已经恢复并获得授权”。
func (m *EntityManager) DeclaredCompanionsReady(id int64) bool {
	ids := DeclaredCompanionIDs(id)
	if len(ids) == 0 {
		return true
	}
	principalID := DeclaredPrincipalID(id)
	m.addMu.Lock()
	defer m.addMu.Unlock()
	principal := m.entities.Get(principalID)
	if principal == nil || principal.IsRemoved() {
		return false
	}
	for _, childID := range ids {
		child := m.entities.Get(childID)
		gate := gateOf(child)
		if gate == nil || gate.parent != principal || child.IsRemoved() {
			return false
		}
	}
	return true
}

// DeclaredCompanionsReady 检查实体所属 Manager 中的固定伴生是否全部可用于当前调度。
func DeclaredCompanionsReady(e IThreadSafeEntity) bool {
	if e == nil || e.Base() == nil {
		return false
	}
	if len(DeclaredCompanionIDs(e.ID())) == 0 {
		return true
	}
	m := e.Base().owningManager()
	return m != nil && m.DeclaredCompanionsReady(e.ID())
}

// PrepareDeclaredCompanions 是框架 I/O 准备入口。先恢复主体和各自独立的 DAO，再把 managed ID
// 交给 Nest 的统一写批次；本方法既不取得远端权限，也不在 I/O worker 上执行 Entity 回调。
func (access *ManagerAccess) PrepareDeclaredCompanions(ctx context.Context, id int64) ([]int64, error) {
	ids := DeclaredCompanionIDs(id)
	if len(ids) == 0 {
		return nil, nil
	}
	if err := fctx.BlockingError("entity.PrepareDeclaredCompanions"); err != nil {
		return nil, err
	}
	if access == nil || access.manager == nil {
		return nil, ErrEntityNotManaged
	}
	if ctx == nil {
		ctx = context.Background()
	}
	principalID := DeclaredPrincipalID(id)
	if !kindHasNoAuthority(GetEntityKindFromID(principalID)) && access.manager.Get(principalID) == nil && access.currentLoader().loader == nil {
		return nil, fmt.Errorf("entity: declared principal %d requires the DataEngine aggregate loader", principalID)
	}
	principal, err := access.Get(ctx, principalID, EntityCategoryNone)
	if err != nil {
		return nil, err
	}
	if principal == nil {
		return nil, fmt.Errorf("entity: declared principal %d: %w", principalID, ErrAuthorityEntityNotFound)
	}
	if !principal.Touch() {
		return nil, ErrEntityRemoved
	}
	defer func() { _ = RunLocal(ctx, principal.UnTouch) }()
	var remoteIDs []int64
	if IsEntityKindRemoteManaged(principal.GetEntityKind()) {
		remoteIDs = append(remoteIDs, principalID)
	}
	for _, childID := range ids {
		kind := GetEntityKindFromID(childID)
		if !kindHasNoAuthority(kind) && access.currentLoader().loader == nil {
			return nil, fmt.Errorf("entity: declared companion %d requires the DataEngine aggregate loader", childID)
		}
		child, err := access.Get(ctx, childID, EntityCategoryNone)
		if err != nil && !errors.Is(err, ErrAuthorityEntityNotFound) {
			return nil, err
		}
		if child == nil {
			// 删档不是缺少首个版本，不能重建。上面的错误分类已保留 deleted 哨兵。
			// 普通持久伴生与主体原子创建，冷恢复时缺失不能擅自补空；managed 实例只作待认领的本地构建，
			// 初始 DAO 由紧接着的远端批次完整提交。
			if !IsEntityKindRemoteManaged(kind) && !kindHasNoAuthority(kind) {
				return nil, fmt.Errorf("entity: declared companion %d is missing from the principal aggregate: %w", childID, ErrAuthorityEntityNotFound)
			}
			param := &EntityCreateParam{IsCreate: true, Kind: kind, Id: childID, CompanionOf: principalID, CompanionDetached: true}
			var createErr error
			dispatchErr := RunLocal(ctx, func() { child, createErr = access.manager.Create(param) })
			err = errors.Join(createErr, dispatchErr)
			if errors.Is(err, ErrEntityExists) {
				child, err = access.manager.Get(childID), nil
			}
			if err != nil {
				return nil, err
			}
			if child == nil {
				return nil, ErrEntityRemoved
			}
		}
		if IsEntityKindRemoteManaged(kind) {
			remoteIDs = append(remoteIDs, childID)
		}
	}
	return remoteIDs, nil
}

// DeclaredCompanionGrant 是真实 Remote 写批次的能力证明；只允许独占、同实例、尚未定稿的租约。
type DeclaredCompanionGrant interface {
	AllowsExclusiveCompanionLocked(IThreadSafeRemoteEntity) bool
}

// AttachDeclaredCompanions 仅恢复生成定义中固定的关系，不是业务关系变更。
// 与普通冷加载一样，关系恢复不随随后业务 handler 的回滚撤销。managed 成员仍须在锁内逐个验证真实写门。
func (access *ManagerAccess) AttachDeclaredCompanions(permit entitypermit.Token, id int64, grant DeclaredCompanionGrant) error {
	if !permit.Valid() {
		return ErrCompanionScope
	}
	if access == nil || access.manager == nil {
		return ErrEntityNotManaged
	}
	m := access.manager
	principalID := DeclaredPrincipalID(id)
	ids := DeclaredCompanionIDs(principalID)
	if len(ids) == 0 {
		return nil
	}
	principal := m.Get(principalID)
	if principal == nil {
		return ErrEntityRemoved
	}
	return WithGuardScope(permit, "declared_companion_restore", func(scope *GuardScope) error {
		members := []IThreadSafeEntity{principal}
		for _, childID := range ids {
			child := m.Get(childID)
			if child == nil {
				return ErrEntityRemoved
			}
			members = append(members, child)
		}
		// 只 Try，不在拓扑变化期间等待其他物理域。失败回到 Nest 原有的有界重投路径。
		for _, member := range members {
			if !scope.Guard().TryRequireEntity(permit, member) {
				return ErrCompanionBusy
			}
		}
		for _, member := range members {
			if companionNeedsRemoteGrant(member) {
				remote, ok := member.(IThreadSafeRemoteEntity)
				if !ok || grant == nil || !grant.AllowsExclusiveCompanionLocked(remote) {
					return ErrRemoteFenced
				}
			}
		}
		var changes []*CompanionChange
		defer func() {
			for _, change := range changes {
				change.Release()
			}
		}()
		for _, child := range members[1:] {
			m.addMu.Lock()
			gate := gateOf(child)
			attached := gate != nil && gate.parent == principal
			m.addMu.Unlock()
			if attached {
				continue
			}
			change, err := m.reserveCompanion(principalID, child.ID(), true, false, nil)
			if err != nil {
				return err
			}
			changes = append(changes, change)
		}
		for _, change := range changes {
			change.Apply()
		}
		return nil
	})
}
