package lobby

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/tjbdwanghaibo/roost-core/service/relay/token"
)

// ErrFrameMismatch：客户端声明的帧策略与服务端为玩法或房间冻结的策略不一致；不降级或升级其他房间。
var ErrFrameMismatch = errors.New("lobby: client and room frame policies do not match")

// FramePolicyAd 是 etcd 中 relay.frame_policies.<name> 的能力声明；digest 已包含两条消息白名单与 Hz。
// 不把消息权限表交给客户端，也不能根据客户端传来的频率生成策略。
type FramePolicyAd struct {
	Hz     int    `json:"hz"`
	Digest string `json:"digest"`
}

func (r GameRule) framePolicy(mode string) string { return r.FramePolicies[strings.ToLower(mode)] }

// 未具备 FC 恢复与存储写者 fence 的契约时，不签入可迁移房，也不选择替代进程。
func allowedFrameDelivery(frame, profile string) bool {
	return frame == "" || profile == "" || profile == DeliverySession
}

func (r GameRule) validateFrames() error {
	for mode, name := range r.FramePolicies {
		if !ruleNamePattern.MatchString(mode) || !ruleNamePattern.MatchString(name) {
			return fmt.Errorf("mode %q: frame policy %q and mode must be 1..64 lowercase letters, digits, _ or -", mode, name)
		}
		if !allowedFrameDelivery(name, r.modeRule(mode).Delivery) {
			return fmt.Errorf("mode %s: frame_policy supports only ordinary and session rooms", mode)
		}
	}
	return nil
}

// 建房只要求所需名称与完整广告；既有房必须逐项匹配冻结参数。启动身份在 liveRoute 里另外比较。
func (r Relay) supportsFrame(name string, frozen *FramePolicyAd, profile, deliveryPolicy string) bool {
	if name == "" {
		return true
	}
	if !allowedFrameDelivery(name, profile) || (profile == DeliverySession && !slices.Contains(r.FrameSessionPairs[name], deliveryPolicy)) {
		return false
	}
	p, ok := r.FramePolicies[name]
	return ok && r.BootID != "" && (p.Hz == 30 || p.Hz == 60) && token.ValidFrameIdentity(name, p.Digest) && (frozen == nil || p == *frozen)
}

// 先按帧能力筛选再排名，避免读取无资格实例的负载。不改发现层返回的切片。
func (s relaySnapshot) withFrame(name string, frozen *FramePolicyAd, profile, deliveryPolicy string) relaySnapshot {
	if name == "" {
		return s
	}
	ads := make([]Relay, 0, len(s.ads))
	for _, r := range s.ads {
		if r.supportsFrame(name, frozen, profile, deliveryPolicy) {
			ads = append(ads, r)
		}
	}
	s.ads = ads
	return s
}
