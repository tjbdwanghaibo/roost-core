package entitysync

import (
	"context"
	"fmt"
	"maps"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/framework/entity"
	"github.com/tjbdwanghaibo/roost-core/framework/sync/frame"
)

// 同一接收端跨 Hold/Ready 不做本地 Reset。撤掉 A、B 仍订阅但等待重载，
// 区分服务端换代和已应用视图换代；不规定等待重载时必须发或不发空 Full。
func TestHoldReadyRebuildsViewWhenRemainingSubjectReloads(t *testing.T) {
	const removed, remaining int64 = 17, 29
	client := NewDecoder(frame.DefaultLimits()) // 内含同一条流的 frame.Receiver
	view := map[int64]string{}
	var received []ReceivedFrame
	m := newTestManager(t, TransportFunc(func(_ context.Context, _ SessionID, raw []byte) error {
		f, err := client.Decode(raw)
		if err != nil {
			return err
		}
		if f.Kind == frame.Full {
			clear(view)
		}
		for _, obj := range f.Objects {
			if obj.Operation == frame.ObjectRemove {
				delete(view, obj.SubjectID)
				continue
			}
			// 本次场景只创建对象，不修改其内容；检查应用的确实是快照而非旧对象续更。
			if obj.Operation != frame.ObjectCreate || len(obj.Components) != 1 || !obj.Components[0].Update.Full {
				return fmt.Errorf("unexpected object, want create with a full snapshot: %+v", obj)
			}
			view[obj.SubjectID] = string(obj.Components[0].Update.Payload.BytesCopy())
		}
		received = append(received, f)
		return nil
	}), ManagerConfig{})
	open(t, m, 1)
	old := labelledSubject(remaining, "before-unload")
	for _, state := range []*entity.SubjectSyncState{labelledSubject(removed, "removed"), old} {
		if err := m.Register(state); err != nil {
			t.Fatal(err)
		}
		mustSubscribe(t, m, 1, state.SubjectID(), entity.SyncProfile{})
	}
	mustFlush(t, m)
	initial := map[int64]string{removed: "snapshot:removed", remaining: "snapshot:before-unload"}
	if len(received) != 1 || received[0].Kind != frame.Full || !maps.Equal(view, initial) {
		t.Fatalf("initial frames=%v, applied view=%v", received, view)
	}
	if err := m.HoldSession(1); err != nil {
		t.Fatal(err)
	}
	newEpoch := m.session(1).epoch
	if newEpoch <= received[0].Epoch {
		t.Fatalf("Hold epoch=%d, receiver's first epoch=%d", newEpoch, received[0].Epoch)
	}
	if err := m.Unsubscribe(1, removed); err != nil {
		t.Fatal(err)
	}
	old.Close() // 实体卸载关闭同步状态，不是 Unregister；remaining 的订阅仍在。
	if !m.SubjectAwaitsReload(remaining) || len(m.Subscribers(removed)) != 0 {
		t.Fatal("expected only the remaining subscription, awaiting reload")
	}
	mustFlush(t, m)
	if len(received) != 1 || !maps.Equal(view, initial) {
		t.Fatalf("while held: frames=%d, applied view=%v; want the original view", len(received), view)
	}
	if err := m.ReadySession(1); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		mustFlush(t, m)
	}
	beforeReload := len(received)
	t.Logf("Ready, 3 flushes before reload: new frames=%d, server epoch=%d, last applied epoch=%d, view=%v",
		beforeReload-1, newEpoch, received[beforeReload-1].Epoch, view)
	if beforeReload == 1 && !maps.Equal(view, initial) || beforeReload > 1 && len(view) != 0 {
		t.Fatalf("view before reload is inconsistent with the %d frame(s) applied since Ready: %v", beforeReload-1, view)
	}

	if err := m.Rebind(labelledSubject(remaining, "reloaded")); err != nil {
		t.Fatal(err)
	}
	mustFlush(t, m)
	if len(received) != beforeReload+1 || received[1].Kind != frame.Full || received[1].Epoch != newEpoch {
		t.Fatalf("first frame after Hold must open epoch %d with Full, and reload must deliver a frame: %+v", newEpoch, received[1:])
	}
	last := received[len(received)-1]
	if last.Epoch != newEpoch || !maps.Equal(view, map[int64]string{remaining: "snapshot:reloaded"}) {
		t.Fatalf("after reload: epoch=%d, applied view=%v; want only the reloaded snapshot in epoch %d", last.Epoch, view, newEpoch)
	}
	t.Logf("rebound: first frame after Hold is Full, last applied epoch=%d, view=%v", last.Epoch, view)
}
