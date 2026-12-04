//go:build worldtbsownerperf && worldtbsownerlongrun && worldtbsownerrecycle

package handler_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"example.com/worldtbs-owner-check/game/modules/skillbook"
	"example.com/worldtbs-owner-check/game/modules/worldowners"
	state "example.com/worldtbs-owner-check/game/modules/worldtbsstate"
	b "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs/skillbattle"
	mongodriver "go.mongodb.org/mongo-driver/v2/mongo"
)

const ownerRecycleProtocol = "worldtbs.owner.repeated-close.v1"

type ownerRecycleConfig struct {
	Profile string `json:"profile"`
	Scope   string `json:"scope"`
	Stage   string `json:"stage"`
	Cycles  int    `json:"cycles"`
}
type ownerRecyclePlan struct {
	Shape           ownerOpenShape `json:"shape"`
	MainRounds      int            `json:"main_rounds"`
	TailRounds      int            `json:"disposal_tail_rounds"`
	CloseRound      int            `json:"close_round"`
	CooldownSeconds int            `json:"cooldown_seconds"`
}

func ownerRecycleShape(c ownerRecycleConfig) (ownerRecyclePlan, error) {
	if c.Cycles != 3 || (c.Scope != "session" && c.Scope != "fixture") || (c.Stage != "smoke" && c.Stage != "target") {
		return ownerRecyclePlan{}, fmt.Errorf("invalid repeated-close configuration")
	}
	shape, err := ownerOpenShapeFor(ownerOpenConfig{Profile: c.Profile, Mode: "lifecycle", Stage: "target"})
	if err != nil {
		return ownerRecyclePlan{}, err
	}
	p := ownerRecyclePlan{Shape: shape, MainRounds: shape.Seconds * shape.RateN / shape.RateD, CooldownSeconds: 30}
	if c.Stage == "smoke" {
		p.MainRounds = 7
		p.CooldownSeconds = 2
		p.Shape.Seconds = 0
	}
	p.CloseRound = shape.Warmup + p.MainRounds
	for p.CloseRound%18 != 9 {
		p.CloseRound++
		p.TailRounds++
	}
	return p, nil
}
func ownerRecycleRows(t *testing.T, path string) ownerRows {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rows ownerRows
	if err = json.Unmarshal(data, &rows); err != nil || len(rows) != 64 {
		t.Fatal("incomplete authority evidence", err)
	}
	return rows
}
func ownerRecycleReadAll(t *testing.T, h *ownerFixture) ownerRows {
	t.Helper()
	rows := ownerRows{}
	for id := int64(100001); id <= 100064; id++ {
		rows[id] = h.read(t, id)
	}
	return rows
}
func ownerRecycleSame(t *testing.T, h *ownerFixture, want ownerRows) {
	t.Helper()
	for id, row := range want {
		if h.read(t, id) != row {
			t.Fatalf("authority changed unexpectedly for %d", id)
		}
		h.assertRawMongo(t, row)
	}
}

// Every reflect.Value is scoped to this quiescent call. No unsafe, mutation,
// external callbacks or retained reflection handles are used.
func ownerRecycleClosed(t *testing.T, h *ownerFixture, battles []*ownerPerfBattle) {
	t.Helper()
	for _, p := range battles {
		cv := reflect.ValueOf(p.campaign).Elem()
		control := cv.FieldByName("state").FieldByName("Control")
		if control.FieldByName("memory").IsNil() || !control.FieldByName("wire").IsNil() || control.FieldByName("memory").Elem().FieldByName("pending").Len() != len(p.ids) {
			t.Fatal("closing must discard one paid pending per owner from the typed boundary")
		}
		before := p.committed
		if err := p.session.Close(); err != nil {
			t.Fatal(err)
		}
		if err := p.session.Close(); err != nil {
			t.Fatal(err)
		}
		if _, _, err := p.session.Inputs(); !errors.Is(err, state.ErrClosed) {
			t.Fatal("closed Inputs", err)
		}
		for _, req := range p.requests {
			if err := p.session.Commit(t.Context(), req.Commit); !errors.Is(err, state.ErrClosed) {
				t.Fatal("closed Commit", err)
			}
			break
		}
		if _, err := p.campaign.NextRound(); err == nil {
			t.Fatal("closed campaign reports a round")
		}
		if _, err := p.campaign.Step(t.Context(), b.Round{ID: "closed-probe", Number: p.round + 1}); err == nil {
			t.Fatal("closed campaign accepted work")
		}
		if p.committed != before || len(p.campaign.Units()) != 0 {
			t.Fatal("closed controller published business")
		}
		sv := reflect.ValueOf(p.session).Elem()
		if sv.FieldByName("owners").Len() != 0 || !sv.FieldByName("closeController").IsNil() {
			t.Fatal("Session retains owner/controller roots")
		}
		if !control.FieldByName("memory").IsNil() || !control.FieldByName("wire").IsNil() || cv.FieldByName("business").Len() != 0 {
			t.Fatal("Campaign retains candidate/business roots")
		}
		store := cv.FieldByName("store").Elem().FieldByName("storeState").Elem()
		if !store.FieldByName("closed").Bool() {
			t.Fatal("battle store not closed")
		}
		for _, name := range []string{"world", "held", "plans", "blocked"} {
			if store.FieldByName(name).Len() != 0 {
				t.Fatal("battle store retains", name)
			}
		}
	}
	coordinator := reflect.ValueOf(h.owners).Elem()
	if coordinator.FieldByName("sessions").Len() != 0 || coordinator.FieldByName("occupied").Len() != 0 {
		t.Fatal("coordinator retains sessions/reservations")
	}
}
func ownerRecycleFixtureClosed(t *testing.T, h *ownerFixture) {
	t.Helper()
	h.close(t)
	h.close(t)
	if h.runtime.Ready() || h.scheduler.Running() {
		t.Fatal("fixture remains running")
	}
	if _, err := h.owners.Read(t.Context(), 100001); !errors.Is(err, state.ErrClosed) {
		t.Fatal("coordinator not closed", err)
	}
	if _, err := skillbook.Resolver(h.registry); err == nil {
		t.Fatal("skillbook not stopped")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := h.mongo.Ping(ctx); !errors.Is(err, mongodriver.ErrClientDisconnected) {
		t.Fatal("Mongo client not disconnected", err)
	}
}

// Previous authority is an oracle only. It never initializes a controller or
// substitutes for the real Session.Inputs/Commit path.
func ownerRecycleEpoch(t *testing.T, h *ownerFixture, cfg ownerRecycleConfig, plan ownerRecyclePlan, epoch int, root string, observe *ownerRecycleObserver) {
	t.Helper()
	folder := filepath.Join(root, fmt.Sprintf("epoch-%d", epoch))
	if err := os.Mkdir(folder, 0755); err != nil {
		t.Fatal(err)
	}
	previous := ownerRows{}
	if epoch > 1 {
		previous = ownerRecycleRows(t, filepath.Join(root, fmt.Sprintf("epoch-%d", epoch-1), "authority.json"))
		ownerRecycleSame(t, h, previous)
	}
	same, err := worldowners.FromRegistry(h.registry)
	if err != nil || same != h.owners {
		t.Fatal("coordinator identity changed", err)
	}
	battles := ownerOpenBattles(t, h, plan.Shape.Battles, plan.Shape.Units)
	if h.access.Len() != 64 {
		t.Fatal("entity population differs", h.access.Len())
	}
	initial := ownerRows{}
	staleRejected, executorRejected := 0, 0
	for _, p := range battles {
		if n, err := p.campaign.NextRound(); err != nil || n != 1 {
			t.Fatal("encounter was resumed", n, err)
		}
		control := reflect.ValueOf(p.campaign).Elem().FieldByName("state").FieldByName("Control")
		if control.FieldByName("memory").IsNil() || !control.FieldByName("wire").IsNil() || control.FieldByName("memory").Elem().FieldByName("pending").Len() != 0 {
			t.Fatal("new encounter not empty/typed")
		}
		for id, row := range p.initial {
			initial[id] = row
			if epoch == 1 {
				if row.State.Generation != 1 || row.State.Charge != 1_000_000 || row.State.Last != (state.Receipt{}) {
					t.Fatal("initial claim differs")
				}
				continue
			}
			prior := previous[id]
			expected := prior
			expected.Revision++
			expected.State.Generation++
			expected.State.Executor = row.State.Executor
			expected.State.Last = state.Receipt{}
			if row != expected || row.State.Executor == prior.State.Executor {
				t.Fatal("claim changed business state or reused executor")
			}
			commit := b.OwnerCommit{BattleID: prior.State.Last.Key.BattleID, PlanID: "stale-generation-probe", Before: row.State.Unit, ChargeBefore: row.State.Charge, ChargeAfter: row.State.Charge}
			commit.Outcome.Unit = row.State.Unit
			req := state.CommitRequest{ExpectedRevision: row.Revision, Generation: row.State.Generation, Executor: row.State.Executor, Commit: commit}
			if changed, err := state.Apply(row.State, row.Revision, req); err != nil || !changed.Changed {
				t.Fatal("negative probe would not be valid with current generation", err)
			}
			req.Generation = prior.State.Generation
			if _, err := h.settled.Commit(t.Context(), int64(row.State.Unit.ID), req); !errors.Is(err, state.ErrGeneration) {
				t.Fatal("stale generation was not rejected with current executor and matching revision", err)
			}
			staleRejected++
			req.Generation, req.Executor = row.State.Generation, prior.State.Executor
			if _, err := h.settled.Commit(t.Context(), int64(row.State.Unit.ID), req); !errors.Is(err, state.ErrGeneration) {
				t.Fatal("stale executor was not rejected with current generation and matching revision", err)
			}
			executorRejected++
		}
	}
	if err := h.runtime.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	ownerRecycleSame(t, h, initial)
	writeOwnerJSON(t, filepath.Join(folder, "initial.json"), initial)
	observe.mark("owners_claimed", epoch, 64, time.Now())
	for round := 0; round < plan.Shape.Warmup; round++ {
		ownerRecycleParallelRound(t, battles, plan.Shape.States)
	}
	observe.mark("warmup_complete", epoch, 64, time.Now())
	ownerRecycleLoad(t, h, battles, plan.Shape, plan.MainRounds, epoch, "main", folder, observe)
	if plan.TailRounds > 0 {
		ownerRecycleLoad(t, h, battles, plan.Shape, plan.TailRounds, epoch, "disposal_tail", folder, observe)
	}
	observe.mark("disposal_tail_done", epoch, 64, time.Now())
	if err := h.runtime.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !ownerOpenStatsClean(h.runtime.Projector.Stats()) {
		t.Fatal("unclean projection")
	}
	final := ownerRows{}
	for _, p := range battles {
		if p.round != uint64(plan.CloseRound) || p.committed != plan.CloseRound*len(p.ids) {
			t.Fatal("business round/commit counts differ")
		}
		for i, id := range p.ids {
			row := h.read(t, id)
			start := initial[id]
			if row.State.Unit != p.last[i].Unit || row.State.Charge != start.State.Charge-int64((p.round+1)/2) || row.Revision != start.Revision+p.round || row.State.Generation != start.State.Generation || row.State.Executor != start.State.Executor {
				t.Fatal("final authority differs from current epoch")
			}
			expected := p.expected[row.State.Unit.ID]
			req := p.requests[row.State.Unit.ID]
			encoded, err := json.Marshal(req)
			if err != nil {
				t.Fatal(err)
			}
			hash := sha256.Sum256(encoded)
			expected.State.Last = state.Receipt{Key: state.Key{BattleID: req.Commit.BattleID, Round: p.round, UnitID: row.State.Unit.ID}, Digest: hex.EncodeToString(hash[:]), ExpectedRevision: req.ExpectedRevision, Revision: expected.Revision}
			if expected != row {
				t.Fatal("last actual request receipt differs")
			}
			h.assertRawMongo(t, row)
			final[id] = row
		}
	}
	checkOwnerEvidenceRoundTrip(t, final)
	writeOwnerJSON(t, filepath.Join(folder, "authority.json"), final)
	// Last requests are archived separately, never retained in the parent.
	requests := map[int64]state.CommitRequest{}
	for _, p := range battles {
		for id, req := range p.requests {
			requests[int64(id)] = req
		}
	}
	writeOwnerJSON(t, filepath.Join(folder, "last-requests.json"), requests)
	observe.mark("authority_verified", epoch, 64, time.Now())
	ownerRecycleClosed(t, h, battles)
	if err := h.runtime.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	ownerRecycleSame(t, h, final)
	if !ownerOpenStatsClean(h.runtime.Projector.Stats()) {
		t.Fatal("close changed projection")
	}
	observe.mark("sessions_closed", epoch, 64, time.Now())
	writeOwnerJSON(t, filepath.Join(folder, "checks.json"), map[string]any{"protocol": ownerRecycleProtocol, "epoch": epoch, "pid": os.Getpid(), "control_memory_candidates": ownerMemoryCandidates, "close_round": plan.CloseRound, "owners": len(final), "stale_generation_rejected": staleRejected, "stale_executor_rejected": executorRejected, "separate_authorization_probes": true, "paid_pending_discarded": 64, "claim_and_authority_verified": true, "closed_roots_empty": true, "close_no_refund_or_commit": true})
}
func TestWorldtbsOwnerRepeatedClose(t *testing.T) {
	raw := os.Getenv("ROOST_WORLDTBS_RECYCLE_CONFIG")
	if raw == "" {
		t.Skip("explicit repeated-close configuration required")
	}
	var cfg ownerRecycleConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	plan, err := ownerRecycleShape(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !ownerMemoryCandidates || (cfg.Stage == "smoke") != ownerPerfRace {
		t.Fatal("candidate/race mode mismatch")
	}
	root := os.Getenv("ROOST_WORLDTBS_WAL")
	if root == "" {
		t.Fatal("missing evidence root")
	}
	if err := os.MkdirAll(root, 0755); err != nil {
		t.Fatal(err)
	}
	observe := ownerRecycleObserve(t)
	ok := false
	defer func() { observe.finish(t, filepath.Join(root, "recycle-observations.json"), cfg, plan, ok) }()
	observe.mark("process_baseline", 0, -1, time.Now())
	cool := func(epoch int) {
		if err := ownerOpenUntil(t.Context(), time.Now().Add(time.Duration(plan.CooldownSeconds)*time.Second)); err != nil {
			t.Error(err)
		}
		observe.mark("natural_cooldown_finished", epoch, -1, time.Now())
	}
	scenario := "recycle" + cfg.Scope
	if cfg.Scope == "session" {
		ok = t.Run("fixture_lifetime", func(fixtureChild *testing.T) {
			h := openOwnerFixture(fixtureChild, scenario)
			if h.access.Len() != 0 {
				fixtureChild.Fatal("fresh entity manager already populated")
			}
			observe.mark("fixture_ready", 0, 0, time.Now())
			for epoch := 1; epoch <= cfg.Cycles; epoch++ {
				if !fixtureChild.Run(fmt.Sprintf("epoch_%d", epoch), func(child *testing.T) { ownerRecycleEpoch(child, h, cfg, plan, epoch, root, observe) }) {
					return
				}
				observe.mark("session_scope_released", epoch, 64, time.Now())
				cool(epoch)
			}
			ownerRecycleFixtureClosed(fixtureChild, h)
			observe.mark("fixture_closed", 0, h.access.Len(), time.Now())
		})
		observe.mark("fixture_scope_released", 0, -1, time.Now())
		if ok {
			cool(0)
		}
	} else {
		ok = true
		for epoch := 1; epoch <= cfg.Cycles; epoch++ {
			passed := t.Run(fmt.Sprintf("epoch_%d", epoch), func(child *testing.T) {
				h := openOwnerFixture(child, scenario)
				if h.access.Len() != 0 {
					child.Fatal("fresh entity manager already populated")
				}
				observe.mark("fixture_ready", epoch, 0, time.Now())
				ownerRecycleEpoch(child, h, cfg, plan, epoch, root, observe)
				ownerRecycleFixtureClosed(child, h)
				observe.mark("fixture_closed", epoch, h.access.Len(), time.Now())
			})
			observe.mark("fixture_scope_released", epoch, -1, time.Now())
			if !passed {
				ok = false
				break
			}
			cool(epoch)
		}
	}
	if !ok {
		t.Error("repeated lifecycle incomplete")
	}
}
func TestOwnerRecyclePlan(t *testing.T) {
	for _, profile := range []string{"A", "B"} {
		for _, scope := range []string{"session", "fixture"} {
			for _, stage := range []string{"smoke", "target"} {
				p, err := ownerRecycleShape(ownerRecycleConfig{Profile: profile, Scope: scope, Stage: stage, Cycles: 3})
				if err != nil {
					t.Fatal(err)
				}
				want := 27
				if stage == "target" {
					want = 297
					if profile == "B" {
						want = 171
					}
				}
				if p.CloseRound != want || p.Shape.Battles*p.Shape.Units != 64 || p.Shape.Warmup != 20 || p.CloseRound%18 != 9 {
					t.Fatal("fixed plan changed", p)
				}
			}
		}
	}
	for _, cfg := range []ownerRecycleConfig{{Profile: "A", Scope: "session", Stage: "target", Cycles: 2}, {Profile: "X", Scope: "session", Stage: "target", Cycles: 3}, {Profile: "A", Scope: "unknown", Stage: "target", Cycles: 3}, {Profile: "A", Scope: "session", Stage: "unknown", Cycles: 3}} {
		if _, err := ownerRecycleShape(cfg); err == nil {
			t.Fatal("invalid configuration accepted")
		}
	}
}
