package worldtbs_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	tb "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
)

// directSiege 由 bothGraphs 设置，config() 读取。本包测试不并行。
var directSiege bool

// bothGraphs 把同一个用例在默认图和 Config.DirectSiegeCommit 打开的图上各跑一遍。
func bothGraphs(t *testing.T, f func(t *testing.T)) {
	t.Helper()
	for _, direct := range []bool{false, true} {
		name := "default"
		if direct {
			name = "direct-siege"
		}
		t.Run(name, func(t *testing.T) {
			directSiege = direct
			defer func() { directSiege = false }()
			f(t)
		})
	}
}

// 每座城的主击都是出击方提交的真实前驱。让城 3 的计算回调停住，观察城 2 已经独立发布而
// 出击方没有提交；然后 Close，再用新引擎恢复。
func TestSiegeSourceWaitsForAllCitiesAcrossClose(t *testing.T) {
	bothGraphs(t, func(t *testing.T) {
		us := []tb.Unit{unit(1, 1, 1, 20, 4), unit(2, 2, 2, 10, 0), unit(3, 3, 2, 10, 0)}
		us[1].City, us[2].City = true, true
		us[2].Counter = 8
		a, b := order(1, tb.Siege, 1, 2), order(2, tb.Siege, 1, 3)
		b.Slot = 2
		p := tb.Plan{ID: "multi-city-cancel", Round: 1, Members: members(us), Orders: []tb.Order{a, b}}
		p.Members[0].MoveTo = 9
		entered := make(chan struct{})
		e, st := start(t, us, 3, func(ctx context.Context, q tb.Task) (tb.Hit, error) {
			if q.Key.Line == 2 {
				close(entered)
				<-ctx.Done()
				return tb.Hit{}, ctx.Err()
			}
			return tb.DefaultCompute(ctx, q)
		})
		r := submit(t, e, p)
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("second city never started")
		}
		for until := time.Now().Add(4 * time.Second); state(t, st, 2).Round != 1; time.Sleep(time.Millisecond) {
			if time.Now().After(until) {
				t.Fatal("first city not independently published")
			}
		}
		if state(t, st, 1) != us[0] {
			t.Fatal("committed source before all targets folded")
		}
		e.Close()
		if _, err := r.Wait(context.Background()); !errors.Is(err, tb.ErrEngineClosed) {
			t.Fatal(err)
		}
		if v, ok := st.Results(p.ID); ok || len(v) != 1 || v[0].Unit.ID != 2 {
			t.Fatal("cancel published unreachable seats", v)
		}
		resume, err := tb.NewEngine(config(2, nil), st)
		if err != nil {
			t.Fatal(err)
		}
		defer resume.Close()
		got := wait(t, submit(t, resume, p))
		ref, _ := start(t, us, 1, nil)
		want := wait(t, submit(t, ref, p))
		if !reflect.DeepEqual(want, got) || state(t, st, 1).Zone != 9 || state(t, st, 1).HP != 20 {
			t.Fatal("bad recovered handoff, city counter or facts", got)
		}
	})
}

// 出击方对同一座城有两次行动，且前相有来袭。只预置城市的回执：重放必须先核对它，再发布
// 缺失的出击方；计算结果不同就拒绝，不发布任何新席位。
func TestSiegePartialReplayRejectsDivergence(t *testing.T) {
	bothGraphs(t, func(t *testing.T) {
		us := []tb.Unit{unit(1, 1, 1, 20, 6), unit(2, 2, 2, 30, 0), unit(3, 3, 2, 20, 4)}
		us[0].Shield, us[0].Counter = 2, 3
		us[1].City, us[1].Shield = true, 5
		a, b := order(9, tb.Siege, 1, 2), order(7, tb.Siege, 1, 2)
		b.Slot = 2
		p := tb.Plan{ID: "partial-siege", Round: 3, Members: members(us), Orders: []tb.Order{a, b, order(4, tb.Intercept, 3, 1)}}
		p.Members[0].MoveTo = 8
		gold, _ := start(t, us, 1, nil)
		want := wait(t, submit(t, gold, p))
		st, err := tb.NewMemoryStore(us)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = st.Begin(p); err != nil {
			t.Fatal(err)
		}
		if err = st.Commit(p.ID, want[1]); err != nil {
			t.Fatal(err)
		}
		bad, err := tb.NewEngine(config(3, func(ctx context.Context, q tb.Task) (tb.Hit, error) {
			h, e := tb.DefaultCompute(ctx, q)
			if q.Key.Line == 9 {
				h.Damage++
			}
			return h, e
		}), st)
		if err != nil {
			t.Fatal(err)
		}
		defer bad.Close()
		if _, err := submit(t, bad, p).Wait(context.Background()); err == nil {
			t.Fatal("divergent city accepted")
		}
		if rows, all := st.Results(p.ID); all || len(rows) != 1 || !reflect.DeepEqual(rows[0], want[1]) {
			t.Fatal("published a missing seat before verification", rows)
		}
		good, err := tb.NewEngine(config(2, nil), st)
		if err != nil {
			t.Fatal(err)
		}
		defer good.Close()
		got := wait(t, submit(t, good, p))
		if !reflect.DeepEqual(got, want) || got[0].Unit.HP != 18 || got[0].Unit.Zone != 8 || got[1].Unit.HP != 23 || got[2].Unit.HP != 17 {
			t.Fatal("lost prior phase, shared shield/counter, duplicate-target edge, or handoff", got)
		}
	})
}

// 同一连通战线：两名出击者、两座城，含前相伤害、反击、攻多座城、同城重复出线和一次移交。
// 四个席位的 16 种回执子集都要能重放出与不中断相同的完整有序回执；14 种非空且不完整的子集
// 换成会改变每个席位回执的计算后，都必须以回执分歧结束，账本保持注入前的样子。
// 回执先在默认图上算出，所以打开开关的那一遍同时检验了「默认图发布一半、开关打开后续完」。
func TestSiegeReceiptSubsetsReplay(t *testing.T) {
	us := []tb.Unit{unit(1, 1, 1, 55, 7), unit(2, 2, 2, 50, 9), unit(3, 3, 3, 60, 0), unit(4, 4, 3, 65, 0)}
	for i := range us {
		us[i].Actions, us[i].Shield, us[i].Counter = 4, 3, 2
	}
	us[2].City, us[3].City = true, true
	p := tb.Plan{ID: "siege-receipt-masks", Round: 4, Members: members(us), Orders: []tb.Order{
		order(1, tb.Intercept, 2, 1), order(2, tb.Clash, 1, 2),
		order(3, tb.Siege, 1, 3), order(4, tb.Siege, 1, 4), order(5, tb.Siege, 1, 3), order(6, tb.Siege, 2, 3),
	}}
	p.Orders[2].Slot, p.Orders[3].Slot, p.Orders[4].Slot, p.Orders[5].Slot = 2, 3, 4, 2
	p.Members[0].MoveTo = 9
	gold, _ := start(t, us, 1, nil)
	want := wait(t, submit(t, gold, p))
	oracle := serialOracle(us, p)
	for _, row := range want {
		if row.Unit != oracle[row.Unit.ID] {
			t.Fatalf("differs from independent phase oracle: %+v", row)
		}
	}
	changed := func(ctx context.Context, q tb.Task) (tb.Hit, error) {
		h, err := tb.DefaultCompute(ctx, q)
		h.Damage++
		return h, err
	}
	alt, _ := start(t, us, 1, changed)
	for i, row := range wait(t, submit(t, alt, p)) {
		if reflect.DeepEqual(row, want[i]) {
			t.Fatalf("negative control would not distinguish seat %d", row.Unit.ID)
		}
	}
	bothGraphs(t, func(t *testing.T) {
		fresh, _ := start(t, us, 3, nil)
		if got := wait(t, submit(t, fresh, p)); !reflect.DeepEqual(got, want) {
			t.Fatalf("ordered receipts differ from the default graph: %v", got)
		}
		for mask := 0; mask < 1<<len(want); mask++ {
			for _, bad := range []bool{false, true} {
				if bad && (mask == 0 || mask == (1<<len(want))-1) {
					continue // 空账本没有旧事实可核对；完整账本直接返回
				}
				func() {
					s, err := tb.NewMemoryStore(us)
					if err != nil {
						t.Fatal(err)
					}
					if _, err = s.Begin(p); err != nil {
						t.Fatal(err)
					}
					var before []tb.Outcome
					for i, row := range want {
						if mask&(1<<i) == 0 {
							continue
						}
						before = append(before, row)
						if err = s.Commit(p.ID, row); err != nil {
							t.Fatalf("seed %04b: %v", mask, err)
						}
					}
					var fn tb.Compute
					if bad {
						fn = changed
					}
					e, err := tb.NewEngine(config(3, fn), s)
					if err != nil {
						t.Fatal(err)
					}
					defer e.Close()
					ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
					defer cancel()
					out, err := submit(t, e, p).Wait(ctx)
					rows, complete := s.Results(p.ID)
					if bad {
						if err == nil || !strings.Contains(err.Error(), "divergent unit receipt") || complete || !reflect.DeepEqual(rows, before) {
							t.Fatalf("divergent replay mask=%04b: err=%v completed=%v rows=%v", mask, err, complete, rows)
						}
					} else if err != nil || !complete || !reflect.DeepEqual(rows, want) || !reflect.DeepEqual(out, want) {
						t.Fatalf("valid replay mask=%04b: err=%v completed=%v rows=%v", mask, err, complete, rows)
					}
				}()
			}
		}
	})
}
