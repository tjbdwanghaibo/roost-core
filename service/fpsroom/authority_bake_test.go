//go:build navintegration

package fpsroom_test

import (
	"context"
	"errors"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navasset"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navmanager"
	r "github.com/tjbdwanghaibo/roost-core/service/fpsroom"
	"os"
	"testing"
	"time"
)

// 与静态导入测试使用相同碰撞源，不是假造的 tile cache。开门/复闭在两条独立
// CPU lane 上与固定旧版寻路并存；权威房间在闭、开、复闭三个版本均可接入。
func TestAuthorityLaneRealRebake(t *testing.T) {
	h := os.Getenv("ROOST_NAVBAKE")
	if h == "" {
		t.Fatal("set ROOST_NAVBAKE for navintegration; refusing to skip real bake")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	m := loadLane(t, h)
	p, q := navasset.Vec3{X: -7}, navasset.Vec3{X: 7}
	var dirty int
	route := func(pin *navmanager.Snapshot) error {
		t.Helper()
		ticket, e := m.Navigation.TryRoute(ctx, pin, p, q, .5)
		if e != nil {
			t.Fatal(e)
		}
		select {
		case got := <-ticket.Done:
			if !got.Matches(pin, ticket.RequestID) {
				t.Fatal("wrong revision")
			}
			return got.Err
		case <-ctx.Done():
			t.Fatal(ctx.Err())
			return ctx.Err()
		}
	}
	previous := m.Navigation.Pin()
	for i, closed := range []bool{false, true} {
		if _, e := r.NewAuthority(baseConfig(m)); e != nil {
			t.Fatal(e)
		}
		ticket, e := m.TryGateMesh(ctx, previous, closed)
		if e != nil {
			t.Fatal(e)
		}
		before := route(previous)
		if i == 0 && !errors.Is(before, navasset.ErrNoPath) || i == 1 && before != nil {
			t.Fatalf("old route %d: %v", i, before)
		}
		var update navmanager.BuildResult
		select {
		case update = <-ticket.Done:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		if update.Err != nil || update.Published != m.Navigation.Pin() || update.Base != previous {
			t.Fatal("invalid rebuild completion", update)
		}
		now := update.Published
		st := now.Bake().Stats()
		if st.Dirty <= 0 || st.Reused <= 0 || st.Dirty+st.Reused != st.Tiles {
			t.Fatal("not a local bake", st)
		}
		dirty = st.Dirty
		if e = route(now); !closed && e != nil || closed && !errors.Is(e, navasset.ErrNoPath) {
			t.Fatal("after change", closed, e)
		}
		if _, ok := now.Bake().Source().Object("lane-shutter"); ok != closed {
			t.Fatal("source/mesh mismatch")
		}
		previous = now
	}
	if _, e := r.NewAuthority(baseConfig(m)); e != nil {
		t.Fatal(e)
	}
	t.Logf("real closed/open/closed revisions 1..%d; %d/%d dirty tiles on reclose", previous.Revision(), dirty, previous.Bake().Stats().Tiles)
}
