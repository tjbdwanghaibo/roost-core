package persistflow

import "github.com/tjbdwanghaibo/roost-core/framework/entity"

func init() { entity.MustRegisterEntityKindCategory(EntityKindAccount, entity.EntityCategory(4)) }

//roost:entity id=192
type Account struct {
	*entity.EntityBase
	entity.DaoManager
	state *StateDao `dao:"states"`
}
