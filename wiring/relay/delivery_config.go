package relay

import (
	"fmt"
	"regexp"
	"strconv"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

// 只有业务语义能进策略白名单，ACK、换主、权限等协议命令不能拿业务消息号授权。
var deliveryKind = map[string]uint8{
	"intent": wire.DeliveryIntent, "event": wire.DeliveryEvent, "latest": wire.DeliveryLatest,
	"delta": wire.DeliveryDelta, "transient": wire.DeliveryTransient,
}

var (
	deliveryPolicyName = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)
	deliveryBucketName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
)

func (c *config) ValidateConfig(bool) error {
	c.policies = nil
	if bucket := c.Relay.DeliveryBucket; bucket != "" {
		if !deliveryBucketName.MatchString(bucket) {
			return fmt.Errorf("relay.delivery_bucket %q must be 1..128 letters, digits, _ or -", bucket)
		}
		if len(c.Relay.DeliveryPolicies) == 0 {
			return fmt.Errorf("relay.delivery_bucket requires a non-empty relay.delivery_policies table")
		}
	}
	if len(c.Relay.DeliveryPolicies) == 0 {
		return nil // 旧配置不启用任何交付策略。
	}
	policies := make(map[string]map[uint32]uint32, len(c.Relay.DeliveryPolicies))
	for name, messages := range c.Relay.DeliveryPolicies {
		key := "relay.delivery_policies." + name
		if !deliveryPolicyName.MatchString(name) || len(messages) == 0 {
			return fmt.Errorf("%s must name a non-empty policy (1..64 lowercase letters, digits, _ or -)", key)
		}
		masks := make(map[uint32]uint32, len(messages))
		for text, kinds := range messages {
			id, err := strconv.ParseUint(text, 10, 32)
			if err != nil || id == 0 || strconv.FormatUint(id, 10) != text {
				return fmt.Errorf("%s.%s: message ID must be canonical decimal in 1..4294967295", key, text)
			}
			var mask uint32
			for _, kind := range kinds {
				k, ok := deliveryKind[kind]
				if !ok {
					return fmt.Errorf("%s.%s: invalid business delivery kind %q (want intent, event, latest, delta or transient)", key, text, kind)
				}
				bit := uint32(1) << k
				if mask&bit != 0 {
					return fmt.Errorf("%s.%s repeats kind %q", key, text, kind)
				}
				mask |= bit
			}
			if mask == 0 {
				return fmt.Errorf("%s.%s requires at least one delivery kind", key, text)
			}
			masks[uint32(id)] = mask
		}
		policies[name] = masks
	}
	c.policies = policies
	return nil
}
