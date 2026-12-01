package entity

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync/atomic"
)

var (
	ErrCompanionDetached = errors.New("entity: explicitly declared companion is detached")
	ErrCompanionKind     = errors.New("entity: invalid or ambiguous companion kind")
	ErrCompanionRelation = errors.New("entity: companion relationship is not authorized")
	ErrCompanionScope    = errors.New("entity: no unambiguous authorized companion in current handler")
	ErrCompanionBusy     = errors.New("entity: companion lock domain busy")
)

type companionKind struct {
	typ      reflect.Type
	parent   EntityKind
	declared bool         // DAO 声明的固定关系，由框架恢复，不走业务 Attach/Detach。
	children []EntityKind // 仅主体有值；发布后不可变，避免每次派发扫描全部 Kind。
}
type companionKinds [1 << EntityKindBits]companionKind

var companionRegistry atomic.Pointer[companionKinds]

func relationKind(kind EntityKind) companionKind {
	if r := companionRegistry.Load(); r != nil {
		return r[kind]
	}
	return companionKind{}
}
func IsCompanionKind(kind EntityKind) bool        { return relationKind(kind).parent != 0 }
func IsCompanionParticipant(kind EntityKind) bool { return relationKind(kind).typ != nil }

// RegisterCompanionKind declares the two concrete entity pointer types and their
// registered kinds at startup, before building instances. A parent may have
// several DIFFERENT child kinds; each child kind has exactly one parent kind.
// Types, kinds and roles cannot be aliased, chained or cycled.
func RegisterCompanionKind[P, C IThreadSafeEntity](principalKind, companionKind EntityKind) error {
	registryMu.Lock()
	defer registryMu.Unlock()
	p, c := reflect.TypeFor[P](), reflect.TypeFor[C]()
	if RemoteKindShared(principalKind) || RemoteKindShared(companionKind) || p.Kind() != reflect.Pointer || c.Kind() != reflect.Pointer || p == c || principalKind == 0 || companionKind == 0 || principalKind == companionKind || kindEntryOf(principalKind) == nil || kindEntryOf(companionKind) == nil {
		return ErrCompanionKind
	}
	var r companionKinds
	if old := companionRegistry.Load(); old != nil {
		r = *old
	}
	for k, x := range r {
		if x.typ == p && k != int(principalKind) || x.typ == c && k != int(companionKind) {
			return ErrCompanionKind
		}
	}
	pp, cc := companionKindDef(p, 0), companionKindDef(c, principalKind)
	if x := r[principalKind]; x.typ != nil && (x.typ != pp.typ || x.parent != pp.parent) {
		return ErrCompanionKind
	}
	if x := r[companionKind]; x.typ != nil && (x.typ != cc.typ || x.parent != cc.parent) {
		return ErrCompanionKind
	}
	cc.declared = r[companionKind].declared
	pp.children = r[principalKind].children
	r[principalKind], r[companionKind] = pp, cc
	companionRegistry.Store(&r)
	return nil
}
func companionKindDef(t reflect.Type, p EntityKind) companionKind {
	return companionKind{typ: t, parent: p}
}

// RegisterDeclaredCompanion 由生成的总注册器在 RegisterCompanionKind 之后调用。
// 声明是固定的一对一关系：UniqueID 跟随主体，Kind 区分实体；没有关系数据的第二份存储。
func RegisterDeclaredCompanion(principalKind, childKind EntityKind) error {
	registryMu.Lock()
	defer registryMu.Unlock()
	old := companionRegistry.Load()
	if old == nil || old[childKind].parent != principalKind || principalKind == 0 || RemoteKindShared(principalKind) || RemoteKindShared(childKind) {
		return ErrCompanionKind
	}
	// 普通子实体的持久归属在本进程，不能随 managed 主体跨服转移。
	if IsEntityKindRemoteManaged(principalKind) && !IsEntityKindRemoteManaged(childKind) {
		return fmt.Errorf("%w: a managed principal requires a managed declared companion", ErrCompanionKind)
	}
	if old[childKind].declared {
		return nil
	}
	next := *old
	next[childKind].declared = true
	next[principalKind].children = append(append([]EntityKind(nil), old[principalKind].children...), childKind)
	slices.Sort(next[principalKind].children)
	companionRegistry.Store(&next)
	return nil
}

// DeclaredPrincipalID 把固定伴生的 ID 归一为主体；其他 ID 保持不变。
func DeclaredPrincipalID(id int64) int64 {
	if k := relationKind(GetEntityKindFromID(id)); k.declared {
		principal, err := PrincipalID(id)
		if err == nil {
			return principal
		}
	}
	return id
}

// DeclaredCompanionIDs 返回按 Kind 排序的完整 ID，managed 与普通伴生遵守同一规则。
// 计算出来的 ID 只说明关系，不能替代 Remote 写权限。
func DeclaredCompanionIDs(principalID int64) []int64 {
	principalID = DeclaredPrincipalID(principalID)
	kind := GetEntityKindFromID(principalID)
	registry := companionRegistry.Load()
	if registry == nil {
		return nil
	}
	children := registry[kind].children
	if len(children) == 0 {
		return nil
	}
	ids := make([]int64, 0, len(children))
	for _, child := range children {
		if id, err := CompanionID(principalID, child); err == nil {
			ids = append(ids, id)
		}
	}
	return ids
}

func IsDeclaredCompanion(kind EntityKind) bool { return relationKind(kind).declared }
func canonicalCompanionID(id int64, kind EntityKind) bool {
	rebuilt, err := BuildEntityID(GetUniqueIDFromEntityID(id), kind)
	return err == nil && id > 0 && rebuilt == id
}

// ID conversion is deterministic metadata, never permission to access a peer.
func CompanionID(principalID int64, childKind EntityKind) (int64, error) {
	k := relationKind(childKind).parent
	if k == 0 || !canonicalCompanionID(principalID, k) {
		return 0, fmt.Errorf("%w: parent=%d child kind=%d", ErrCompanionKind, principalID, childKind)
	}
	return BuildEntityID(GetUniqueIDFromEntityID(principalID), childKind)
}
func PrincipalID(childID int64) (int64, error) {
	c := GetEntityKindFromID(childID)
	p := relationKind(c).parent
	if p == 0 || !canonicalCompanionID(childID, c) {
		return 0, ErrCompanionKind
	}
	return BuildEntityID(GetUniqueIDFromEntityID(childID), p)
}

func normalizeCompanionCreate(param *EntityCreateParam) error {
	if param != nil && param.CompanionDetached && param.CompanionOf == 0 {
		return ErrCompanionRelation
	}
	if param == nil || param.CompanionOf == 0 {
		return nil
	}
	id, err := CompanionID(param.CompanionOf, param.Kind)
	if err != nil {
		return err
	}
	u := GetUniqueIDFromEntityID(id)
	if param.Id != 0 && param.Id != id || param.UniqueID != 0 && param.UniqueID != u {
		return fmt.Errorf("%w: child ID or unique does not match principal", ErrCompanionRelation)
	}
	param.Id = id
	param.UniqueID = u
	return nil
}
