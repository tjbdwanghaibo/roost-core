package account

import (
	"strconv"

	fetcd "github.com/tjbdwanghaibo/roost-core/infra/network/etcd"
	"github.com/tjbdwanghaibo/roost-core/infra/storage/versionstore"
)

// NewEtcdServers 构造区服目录的持久权威。prefix 由接线方独立划定，原样拼十进制服号；
// 0 是清单索引，正数是区服卡（含合服别名）。不扫描发现目录，也不借用进程租约。
func NewEtcdServers(client fetcd.IEtcd, prefix string) (versionstore.Store[int32, GameServer], error) {
	return versionstore.NewEtcdStore(client, prefix, func(id int32) string {
		if id < 0 {
			return ""
		}
		return strconv.FormatInt(int64(id), 10)
	}, versionstore.JSONCodec[GameServer]{})
}
