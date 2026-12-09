package remoteflow

import "github.com/tjbdwanghaibo/roost-core/framework/entity"

func init() {
	entity.MustRegisterEntityKindDefs(entity.EntityKindDef{Kind: EntityKindVault, Category: 1, RemotePolicy: entity.RemotePolicyManaged})
}

//roost:entity id=235 remote=managed
type Vault struct {
	*entity.RemoteEntityBase
	entity.DaoManager
	balance *BalanceDao `dao:"remote_balances"`
	items   *ItemsDao   `dao:"remote_items"`
}
