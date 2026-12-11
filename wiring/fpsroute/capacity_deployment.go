package fpsroute

import "fmt"

// ValidateCapacityDeployment 应在发布整套拓扑/生成 broker 权限前调用。检查真实参与者互相声明、
// 档案与 overlap 相同、数据面与控制面没有 opt-in/off 混接。每节点的房数、内存与席位额可以不同。
// 它不读取远程运行态。已有的全旧 Game+owner 开房不联系 Gate，因而不能在运行时发现仅 Gate 配错；
// 启用的 Gate 仍会在没有预留时拒绝安装。不可把单进程的 New/Permissions 当作全拓扑检查。
func ValidateCapacityDeployment(cs ...Config) error {
	if len(cs) == 0 {
		return ErrConfig
	}
	type endpoint struct {
		ns string
		p  Peer
	}
	m := make(map[endpoint]Config, len(cs))
	for _, c := range cs {
		if err := c.validate(); err != nil {
			return err
		}
		k := endpoint{c.Namespace, c.Local}
		if _, ok := m[k]; ok || c.Catalog == nil {
			return ErrConfig
		}
		m[k] = c
	}
	for _, c := range cs {
		for _, p := range c.Peers {
			other, ok := m[endpoint{c.Namespace, p}]
			if !ok {
				return fmt.Errorf("%w: missing %s %d", ErrConfig, p.Role, p.Process.ServerID)
			}
			back := false
			for _, q := range other.Peers {
				if q == c.Local {
					back = true
					break
				}
			}
			if !back || c.Catalog.Profile() != other.Catalog.Profile() {
				return fmt.Errorf("%w: asymmetric peer/profile", ErrConfig)
			}
			if c.LegacyPushACK != other.LegacyPushACK {
				return fmt.Errorf("%w: incompatible fpsroute wire versions", ErrConfig)
			}
			if (c.Capacity == nil) != (other.Capacity == nil) || c.Capacity != nil && c.Capacity.Overlap != other.Capacity.Overlap {
				return ErrCapacityMode
			}
		}
	}
	return nil
}
