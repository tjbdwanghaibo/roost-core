package roomrun

import (
	"context"
	"errors"
)

// ReleaseFPSConnection 用于 Game Confirmed-close/Presence 的后台处理（不要在 socket writer 等它）。
// 必须匹配已认证玩家及完整连接 nonce，不能按玩家号关闭已经重连的席位。即使通知丢失，
// 后续 RoomReconnect 的更大 SeatEpoch 仍可确认回收旧 Grant；End 还会从 owner 取回未知安装账本。
func (r *Registry) ReleaseFPSConnection(ctx context.Context, player int64, nonce string) error {
	if r == nil || ctx == nil || player <= 0 || nonce == "" {
		return ErrInvalid
	}
	var result error
	for _, backend := range r.byMode {
		b, ok := backend.(*FPS)
		if !ok {
			continue
		}
		b.mu.Lock()
		var entries []*fpsEntry
		for key, e := range b.entries {
			if key.player == player {
				entries = append(entries, e)
			}
		}
		b.mu.Unlock()
		for _, e := range entries {
			err := func() error {
				life, cancel := context.WithTimeout(ctx, b.cfg.Timeout)
				defer cancel()
				if err := e.lock(life); err != nil {
					return err
				}
				defer e.unlock()
				if e.binding.PlayerID != player || e.binding.ConnectionNonce != nonce || e.grant.GrantID == "" {
					return nil
				}
				e.retiring = true
				return b.revoke(life, e.grant)
			}()
			result = errors.Join(result, err)
		}
	}
	return result
}
