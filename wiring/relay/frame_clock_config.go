package relay

import (
	"fmt"
	"slices"
	"strconv"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

// FrameClockConfig 展开在 relay 配置段。嵌套验证器也由 --check-config 执行。
type FrameClockConfig struct {
	FramePolicies map[string]framePolicyConfig `config:"frame_policies" help:"FC1 帧策略表；不写或空表不启用。每个名字声明 hz、inputs 与可选 latest"`
	framePolicies map[string]wire.FrameClockPolicy
}

type framePolicyConfig struct {
	Hz     int      `config:"hz" required:"true" help:"固定时钟档位，30 或 60 Hz"`
	Inputs []string `config:"inputs" required:"true" help:"封帧输入消息号，正 uint32 十进制列表"`
	Latest []string `config:"latest" help:"可覆盖的完整状态消息号，不能与 inputs 重叠"`
}

// 独立模式仍可使用同名业务消息；只在一间房确实同时启用时要求两个白名单互斥。
// 不把消息表发进 etcd。显式配对由 Lobby 的同一 mode 指定；不能从两个单独的能力广告推断兼容。
func sessionFramePairs(frames map[string]wire.FrameClockPolicy, deliveries map[string]map[uint32]uint32) map[string][]string {
	var pairs map[string][]string
	for name, p := range frames {
		if len(p.Latest) != 0 {
			continue
		}
		var compatible []string
		for policy, messages := range deliveries {
			if len(messages) != 0 && !slices.ContainsFunc(p.Inputs, func(id uint32) bool { _, ok := messages[id]; return ok }) {
				compatible = append(compatible, policy)
			}
		}
		if len(compatible) != 0 {
			if pairs == nil {
				pairs = make(map[string][]string)
			}
			slices.Sort(compatible)
			pairs[name] = compatible
		}
	}
	return pairs
}

func frameMessageIDs(ids []string) ([]uint32, error) {
	var out []uint32
	for _, text := range ids {
		n, err := strconv.ParseUint(text, 10, 32)
		if err != nil || n == 0 || strconv.FormatUint(n, 10) != text {
			return nil, fmt.Errorf("message ID %q must be canonical decimal in 1..4294967295", text)
		}
		out = append(out, uint32(n))
	}
	return out, nil
}

func (c *FrameClockConfig) ValidateConfig(bool) error {
	c.framePolicies = nil
	if len(c.FramePolicies) == 0 {
		return nil
	}
	policies := make(map[string]wire.FrameClockPolicy, len(c.FramePolicies))
	for name, value := range c.FramePolicies {
		key := "relay.frame_policies." + name
		if !deliveryPolicyName.MatchString(name) {
			return fmt.Errorf("%s: invalid frame policy name", key)
		}
		inputs, err := frameMessageIDs(value.Inputs)
		if err != nil {
			return fmt.Errorf("%s.inputs: %w", key, err)
		}
		latest, err := frameMessageIDs(value.Latest)
		if err != nil {
			return fmt.Errorf("%s.latest: %w", key, err)
		}
		p := wire.FrameClockPolicy{Hz: value.Hz, Inputs: inputs, Latest: latest}
		if err := p.Validate(); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		policies[name] = p
	}
	c.framePolicies = policies
	return nil
}
