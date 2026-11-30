package worldtbs_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"reflect"
	"testing"
	"time"

	tb "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
)

// Terminate a real child with one city's task still in progress and an unrelated border
// fight already published. No graceful Engine.Close, store Close or user-created checkpoint.
func TestRestartWithOneFrontAlreadyPublished(t *testing.T) {
	us := []tb.Unit{unit(1, 1, 1, 40, 8), unit(2, 2, 2, 100, 0), unit(3, 3, 1, 20, 4), unit(4, 4, 2, 20, 0)}
	us[1].City = true
	p := tb.Plan{ID: "interrupted", Round: 7, Members: members(us), Orders: []tb.Order{order(80, tb.Siege, 1, 2), order(90, tb.Clash, 3, 4)}}
	p.Members[3].MoveTo = 3
	const envKey = "ROOST_WORLD_TBS_CRASH_DIR"
	if dir := os.Getenv(envKey); dir != "" {
		s, err := tb.OpenFileStore(dir, us)
		if err != nil {
			t.Fatal(err)
		}
		eng, err := tb.NewEngine(config(2, func(ctx context.Context, k tb.Task) (tb.Hit, error) {
			if k.Key.Line == 80 {
				<-ctx.Done()
				return tb.Hit{}, ctx.Err()
			}
			return tb.DefaultCompute(ctx, k)
		}), s)
		if err != nil {
			t.Fatal(err)
		}
		submit(t, eng, p)
		limit := time.Now().Add(5 * time.Second)
		for state(t, s, 4).Round != p.Round {
			if time.Now().After(limit) {
				t.Fatal("remote unit never committed")
			}
			time.Sleep(time.Millisecond)
		}
		if u := state(t, s, 4); u.Zone != 3 || u.Epoch != 2 || u.HP != 16 {
			t.Fatal(u)
		}
		os.Exit(73)
	}
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRestartWithOneFrontAlreadyPublished$", "-test.count=1")
	cmd.Env = append(os.Environ(), envKey+"="+dir)
	b, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 73 {
		t.Fatalf("child did not exit at the publication boundary: %v %s", err, b)
	}
	s, err := tb.OpenFileStore(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	pending := s.PendingPlans()
	if len(pending) != 1 || pending[0].ID != p.ID {
		t.Fatal("lost closed input after crash", pending)
	}
	if u := state(t, s, 4); u.HP != 16 || u.Zone != 3 || u.Epoch != 2 {
		t.Fatal("lost committed handoff", u)
	}
	eng, err := tb.NewEngine(config(3, nil), s)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	resumed := wait(t, submit(t, eng, pending[0]))
	baseline, _ := start(t, us, 1, nil)
	expected := wait(t, submit(t, baseline, p))
	if !reflect.DeepEqual(expected, resumed) {
		t.Fatalf("recovered != uninterrupted;\n%v\n%v", resumed, expected)
	}
	if len(s.PendingPlans()) != 0 {
		t.Fatal("closed round remains pending")
	}
	if got := wait(t, submit(t, eng, p)); !reflect.DeepEqual(expected, got) || state(t, s, 4).HP != 16 || state(t, s, 2).HP != 92 {
		t.Fatal("duplicate settlement on replay", got)
	}
}
