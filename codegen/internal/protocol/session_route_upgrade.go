package protocol

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
)

// 以前一个工程清单为升级基线；不能通过先从这一版源文件移走旧业务声明，
// 绕过当前批次的查重，把同一号改读为 routed 信封（反向也不行）。
// 未出现在基线中的历史占号仍须由消费工程显式保留，不声称能从当前源码推断部署史。
func checkSessionRouteUpgrade(path string, d *Definitions) error {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if d.SessionRoute == nil && !bytes.Contains(raw, []byte(`"session_route"`)) && !bytes.Contains(raw, []byte(`"other_session_routes"`)) {
		return nil
	}
	if !isProtocolManifest(raw) {
		return fmt.Errorf("invalid session_route upgrade baseline %s; expected generated protocol manifest", path)
	}
	var old struct {
		Messages []struct {
			Name   string
			ReqID  uint32 `json:"req_id"`
			RespID uint32 `json:"resp_id"`
		}
		Pushes []struct {
			Name string
			ID   uint32 `json:"msg_id"`
		}
		FPS    *sessionRoute  `json:"session_route"`
		Others []sessionRoute `json:"other_session_routes"`
	}
	if err := json.Unmarshal(raw, &old); err != nil {
		return fmt.Errorf("read session_route upgrade baseline: %w", err)
	}
	type ownership struct{ group, name string }
	prev := map[uint32]ownership{}
	for _, m := range old.Messages {
		prev[m.ReqID] = ownership{name: m.Name}
		if m.RespID != 0 {
			prev[m.RespID] = ownership{name: m.Name}
		}
	}
	for _, m := range old.Pushes {
		prev[m.ID] = ownership{name: m.Name}
	}
	if old.FPS != nil {
		old.Others = append(old.Others, *old.FPS)
	}
	for _, g := range old.Others {
		for _, m := range g.Messages {
			owner := g.Group
			if m.Outer == "pb" {
				owner = controlGroup
			}
			prev[m.ID] = ownership{owner, m.Name}
		}
	}
	check := func(id uint32, name string) error {
		r := d.SessionRoute.lookup(id)
		now := ownership{name: name}
		if r != nil {
			now.group = r.Group
		}
		was, ok := prev[id]
		if !ok || was == now || was.group == "" && now.group == "" {
			return nil
		}
		return fmt.Errorf("session_route cannot repurpose allocated msg id %d (%s %s -> %s %s); allocate a fresh ID", id, was.group, was.name, now.group, now.name)
	}
	for _, m := range d.Messages {
		if err := check(m.ReqID, msgName(m)); err != nil {
			return err
		}
	}
	for _, p := range d.Pushes {
		if err := check(p.MsgID, pushName(p)); err != nil {
			return err
		}
	}
	return nil
}
