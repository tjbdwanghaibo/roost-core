package fpsroute

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// ReadCapacitySelection 读取部署方自己的单节点 JSON 配置，不读取环境/磁盘也不注册任何服务。
// {"mode":"off"} 返回 nil；reserved 必须显式给出房数、每房席数、预算。拒绝拼错、重复、null、尾随内容。
// 该文件不是客户端请求，也不自动创建地图或开通 Gate 路由。请在每个参与进程创建 Node 前读取。
func ReadCapacitySelection(r io.Reader) (*CapacityProfile, error) {
	if r == nil {
		return nil, ErrConfig
	}
	const maxSize = 8192
	b, err := io.ReadAll(io.LimitReader(r, maxSize+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxSize {
		return nil, ErrConfig
	}
	d := json.NewDecoder(bytes.NewReader(b))
	t, err := d.Token()
	if err != nil || t != json.Delim('{') {
		return nil, ErrConfig
	}
	var mode string
	var p CapacityProfile
	seen := map[string]bool{}
	fields := map[string]any{"mode": &mode, "rooms": &p.Rooms, "seats_per_room": &p.SeatsPerRoom, "overlap": &p.Overlap, "budget_bytes": &p.BudgetBytes, "other_resident_bytes": &p.OtherResidentBytes, "per_room_resident_bytes": &p.PerRoomResidentBytes, "safety_percent": &p.SafetyPercent, "records": &p.Records}
	for d.More() {
		key, err := d.Token()
		s, ok := key.(string)
		if err != nil || !ok || fields[s] == nil || seen[s] {
			return nil, fmt.Errorf("%w: unknown or repeated capacity setting", ErrConfig)
		}
		seen[s] = true
		var v json.RawMessage
		if err = d.Decode(&v); err != nil || bytes.Equal(v, []byte("null")) || json.Unmarshal(v, fields[s]) != nil {
			return nil, fmt.Errorf("%w: invalid capacity setting %s", ErrConfig, s)
		}
	}
	if t, err = d.Token(); err != nil || t != json.Delim('}') {
		return nil, ErrConfig
	}
	if _, err = d.Token(); !errors.Is(err, io.EOF) {
		return nil, ErrConfig
	}
	if mode == "off" && len(seen) == 1 {
		return nil, nil
	}
	if mode != "reserved" || p.BudgetBytes <= 0 || p.Rooms < 1 || p.Rooms > maxCapRooms || p.SeatsPerRoom < 1 || p.SeatsPerRoom > maxCapSeats || p.Overlap < 0 || p.Overlap > maxCapOverlap || p.OtherResidentBytes < 0 || p.PerRoomResidentBytes < 0 || p.SafetyPercent < 0 || p.SafetyPercent > 1000 || p.Records < 0 {
		return nil, ErrConfig
	}
	return &p, nil
}
