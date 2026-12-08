package account

import (
	"encoding/base64"
	"fmt"
	"strings"
	"time"

	fetcd "github.com/tjbdwanghaibo/roost-core/infra/network/etcd"
	fredis "github.com/tjbdwanghaibo/roost-core/infra/storage/redis"
	domain "github.com/tjbdwanghaibo/roost-core/service/account"
	"github.com/tjbdwanghaibo/roost-core/wiring/mods"
)

// DirectoryPrefixes 从部署唯一的 account.key_prefix 派生永久区服目录和带租约的端点目录。
// 整个 Redis 前缀（含 Cluster hash tag）按原始字节编码成一个路径段；不清理路径、不剥掉花括号，
// 所以含斜杠、点段或互为前缀的不同部署也不会相交。这不是 etcd 的进程发现或 singleton 目录。
func DirectoryPrefixes(keyPrefix string) (servers, endpoints string, err error) {
	if strings.TrimSpace(keyPrefix) == "" {
		return "", "", fmt.Errorf("account.key_prefix is required")
	}
	if err := mods.CheckKeyPrefix("account", keyPrefix); err != nil {
		return "", "", err
	}
	root := "/roost/account/v1/" + base64.RawURLEncoding.EncodeToString([]byte(keyPrefix)) + "/"
	return root + "servers/", root + "endpoints/", nil
}

// StorageConfig 是 account 宿主、运维工具与演练种子的同一份存储装配。两类目录都没有 Redis 回退；
// 地址和临时标签随 etcd 端点租约，运营标签随持久卡片；人数及采样时间在 Redis。调用者再补业务协作者。
func StorageConfig(ec fetcd.IEtcd, redis fredis.IRedis, keyPrefix string, claimTTL time.Duration) (domain.Config, error) {
	serversPrefix, endpointsPrefix, err := DirectoryPrefixes(keyPrefix)
	if err != nil {
		return domain.Config{}, err
	}
	stores, err := domain.NewRedisStores(redis, keyPrefix, claimTTL)
	if err != nil {
		return domain.Config{}, err
	}
	servers, err := domain.NewEtcdServers(ec, serversPrefix)
	if err != nil {
		return domain.Config{}, err
	}
	presence, err := domain.NewSplitPresenceStore(ec, redis, endpointsPrefix, keyPrefix+":presence")
	if err != nil {
		return domain.Config{}, err
	}
	return domain.Config{
		Accounts: stores.Accounts, Identities: stores.Identities, AccountIDs: stores.AccountIDs,
		Roles: stores.Roles, Servers: servers, Names: stores.Names, Slots: stores.Slots,
		Presence: presence, Population: stores.Population, ClaimTTL: claimTTL,
	}, nil
}
