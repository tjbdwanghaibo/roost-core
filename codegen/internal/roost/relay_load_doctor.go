package roost

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/tjbdwanghaibo/roost-core/internal/configschema"
)

// 比较同一部署内的 Lobby/Relay，不能把开发库与生产库互相比较。按服务的 framework
// 而非服务名选取。etcd 注册目录与 NATS 命名空间不同可以是独立池，不强制合并。
// 地址只用于配置内比较，决不打印其内容（URL 可能含凭据）。
func checkRelayLoadStore(root string, m Manifest) CheckItem {
	item := CheckItem{Name: "lobby-relay:load-store", Status: StatusOK}
	type view struct {
		file   string
		target relayLoadTarget
	}
	type pool struct {
		set                        int
		directory, prefix, subject string
	}
	baseline := map[pool]view{}
	var problems, hints []string
	for _, service := range sortedServiceNames(m) {
		kind := m.Services[service].Framework
		if kind != "relay" && kind != "lobby" {
			continue
		}
		for i, file := range serviceConfigFiles(service) {
			raw, _, err := readServiceConfig(filepath.Join(root, filepath.FromSlash(file.rel)), file.secret)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				problems = append(problems, file.rel+": "+err.Error())
				continue
			}
			src, err := serviceConfigSource(raw, file.secret)
			if err != nil {
				problems = append(problems, file.rel+": "+err.Error())
				continue
			}
			target, err := loadTarget(src, kind, file.production)
			if err != nil {
				problems = append(problems, file.rel+": "+err.Error())
				continue
			}
			key := pool{i, singletonEndpoints(serviceConfigDocument{source: src}), target.prefix, target.subject}
			if first, ok := baseline[key]; !ok {
				baseline[key] = view{file.rel, target}
			} else if first.target.db != target.db {
				problems = append(problems, fmt.Sprintf("%s and %s select different Redis logical databases (redis.db); use the same database within this Relay pool", first.file, file.rel))
			} else if first.target.endpoint != target.endpoint {
				hints = append(hints, fmt.Sprintf("%s and %s: different redis.addr / redis.addr_env / redis.cluster_addrs settings; verify they reach the same Redis (aliases, environment and Cluster seeds can differ)", first.file, file.rel))
			}
		}
	}
	if len(problems) > 0 {
		item.Status, item.Detail = StatusFail, strings.Join(append(problems, hints...), "; ")
	} else if len(hints) != 0 {
		item.Status, item.Detail = StatusWarn, strings.Join(hints, "; ")
	} else {
		item.Detail = "Lobby and Relay load-store settings agree within each config set (verify deployed endpoints/environment separately)"
	}
	return item
}

type relayLoadTarget struct {
	endpoint, prefix, subject string
	db                        int64
}

// 按 Redis Mod 的优先级：cluster_addrs（种子集合）> addr_env > addr。这里只比较
// 配置而不解析 DNS、读取环境或访问生产 Redis；不读取或显示密码。Cluster 总是 DB 0。
func loadTarget(src configschema.Source, kind string, production bool) (relayLoadTarget, error) {
	var target relayLoadTarget
	get := func(key string) any { raw, _ := src.Get(key); return raw }
	str := func(key string) string { s, _ := configschema.ParseString(key, get(key)); return s }
	pk := "relay.registry_prefix"
	if kind == "lobby" {
		pk = "lobby.relay_registry_prefix"
	}
	target.prefix, target.subject = str(pk), str(kind+".subject")
	if target.prefix == "" {
		return target, fmt.Errorf("%s is required", pk)
	}
	seeds, err := configschema.ParseStrings("redis.cluster_addrs", get("redis.cluster_addrs"))
	if err != nil {
		return target, errors.New("invalid redis.cluster_addrs")
	}
	if len(seeds) != 0 {
		slices.Sort(seeds)
		target.endpoint = "cluster:" + strings.Join(slices.Compact(seeds), ",")
		return target, nil
	}
	if raw := get("redis.db"); raw != nil {
		target.db, err = configschema.ParseInt("redis.db", raw)
		if err != nil {
			return target, errors.New("invalid redis.db")
		}
	}
	switch {
	case str("redis.addr_env") != "":
		target.endpoint = "env:" + str("redis.addr_env")
	case str("redis.addr") != "":
		target.endpoint = "addr:" + str("redis.addr")
	case !production:
		target.endpoint = "addr:localhost:6379"
	default:
		return target, errors.New("production requires redis.addr, redis.addr_env or redis.cluster_addrs")
	}
	return target, nil
}
