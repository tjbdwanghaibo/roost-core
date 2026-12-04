package handler_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"example.com/worldtbs-owner-check/game/modules/worldowners"
	state "example.com/worldtbs-owner-check/game/modules/worldtbsstate"
	"github.com/tjbdwanghaibo/roost-core/framework/nest"
	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
	b "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs/skillbattle"
)

const ownerCrashRole = "ROOST_WORLDTBS_CRASH_ROLE"
const ownerCrashMode = "ROOST_WORLDTBS_CRASH_MODE"
const ownerCrashPrefix = "WORLDTBS_CRASH_BARRIER "

var crashUniqueIDs = []int64{701, 702, 703}

type ownerCrashEvidence struct {
	Mode              string
	WriterPID         int
	Before            ownerRows
	Expected          ownerRows
	MongoAtKill       ownerRows
	Request           state.CommitRequest
	Committed         []state.CommitRequest
	Applied           int
	Unacked           int
	ExplicitWALSync   bool
	LostReplyObserved bool
	OldRouteRejected  bool
}
type ownerCrashChild struct {
	cmd     *exec.Cmd
	output  bytes.Buffer
	mu      sync.Mutex
	barrier chan string
	done    chan error
	exited  bool
}

func startOwnerCrashChild(t *testing.T, mode, role string) *ownerCrashChild {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestWorldtbsOwnerRealProcessCrashMatrix$", "-test.count=1", "-test.v", "-test.timeout=90s")
	cmd.Env = append(os.Environ(), ownerCrashRole+"="+role, ownerCrashMode+"="+mode)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = cmd.Stdout
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	child := &ownerCrashChild{cmd: cmd, barrier: make(chan string, 1), done: make(chan error, 1)}
	go func() {
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 64*1024), 4<<20)
		for scanner.Scan() {
			line := scanner.Text()
			child.mu.Lock()
			child.output.WriteString(line + "\n")
			child.mu.Unlock()
			if value, ok := strings.CutPrefix(line, ownerCrashPrefix); ok {
				child.barrier <- value
			}
		}
		scanErr := scanner.Err()
		child.done <- errors.Join(cmd.Wait(), scanErr)
	}()
	t.Cleanup(func() {
		if !child.exited {
			_ = cmd.Process.Kill()
			select {
			case <-child.done:
			case <-time.After(10 * time.Second):
				t.Error("child did not exit")
			}
		}
		_, _, root := requireOwnerEnvironment(t, "crash_"+mode)
		child.mu.Lock()
		defer child.mu.Unlock()
		if err := os.WriteFile(filepath.Join(root, role+".log"), child.output.Bytes(), 0600); err != nil {
			t.Error(err)
		}
		t.Logf("%s/%s child output:\n%s", mode, role, child.output.String())
	})
	return child
}
func (c *ownerCrashChild) await(t *testing.T, want string) {
	t.Helper()
	select {
	case got := <-c.barrier:
		if got != want {
			t.Fatal("wrong barrier", got, want)
		}
	case err := <-c.done:
		c.exited = true
		t.Fatal("child exited before barrier", err)
	case <-time.After(60 * time.Second):
		t.Fatal("child failed to reach deterministic barrier")
	}
}
func (c *ownerCrashChild) wait(t *testing.T, killed bool) {
	t.Helper()
	select {
	case err := <-c.done:
		c.exited = true
		if killed {
			if err == nil {
				t.Fatal("writer unexpectedly exited normally")
			}
			status, ok := c.cmd.ProcessState.Sys().(syscall.WaitStatus)
			if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
				t.Fatal("writer did not exit by SIGKILL", c.cmd.ProcessState)
			}
		} else if err != nil {
			t.Fatal("verification process failed", err)
		}
	case <-time.After(60 * time.Second):
		t.Fatal("child did not terminate")
	}
}
func TestWorldtbsOwnerRealProcessCrashMatrix(t *testing.T) {
	requireOwnerEnvironment(t, "crash")
	role, mode := os.Getenv(ownerCrashRole), os.Getenv(ownerCrashMode)
	if role != "" {
		switch mode {
		case "before", "partial", "reply_lost", "wal_only", "checkpoint_lost":
		default:
			t.Fatal("unknown crash mode")
		}
		switch role {
		case "writer":
			writeOwnerCrash(t, mode)
		case "verify":
			verifyOwnerCrash(t, mode)
		case "coldcheck":
			coldCheckOwnerCrash(t, mode)
		default:
			t.Fatal("unknown child role")
		}
		return
	}
	for _, mode := range []string{"before", "partial", "reply_lost", "wal_only", "checkpoint_lost"} {
		if !t.Run(mode, func(t *testing.T) {
			writer := startOwnerCrashChild(t, mode, "writer")
			writer.await(t, mode)
			if err := writer.cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			writer.wait(t, true)
			verify := startOwnerCrashChild(t, mode, "verify")
			verify.wait(t, false)
			cold := startOwnerCrashChild(t, mode, "coldcheck")
			cold.wait(t, false)
		}) {
			break
		}
	}
}
func readOwnerRows(t *testing.T, h *ownerFixture) ownerRows {
	t.Helper()
	rows := ownerRows{}
	for _, unique := range crashUniqueIDs {
		rows[unique] = h.read(t, unique)
	}
	return rows
}
func writeOwnerJSON(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, append(data, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
}
func readOwnerJSON(t *testing.T, path string, value any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(data, value); err != nil {
		t.Fatal(err)
	}
}
func writeOwnerCrash(t *testing.T, mode string) {
	h := openOwnerFixtureMode(t, "crash_"+mode, true)
	for i, unique := range crashUniqueIDs {
		unit := ownerUnit(t, unique, 1)
		if i > 0 {
			unit.Faction = 2
			unit.Zone = 2
		}
		unit.MaxHP = 1000
		if _, err := h.owners.Bootstrap(t.Context(), unique, state.BootstrapRequest{Key: fmt.Sprintf("crash.seed.%d", unique), Unit: unit, Charge: 5}); err != nil {
			t.Fatal(err)
		}
	}
	ids := make([]w.UnitID, 3)
	for i, unique := range crashUniqueIDs {
		id, err := worldowners.EntityID(unique)
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = w.UnitID(id)
	}
	evidence := ownerCrashEvidence{Mode: mode, WriterPID: os.Getpid(), MongoAtKill: ownerRows{}}
	armed := false
	var campaign *b.Campaign
	var last state.CommitRequest
	barrier := func() {
		evidence.Expected = deriveOwnerExpected(t, evidence.Before, evidence.Committed)
		if observed := readOwnerRows(t, h); !reflect.DeepEqual(observed, evidence.Expected) {
			writeOwnerJSON(t, filepath.Join(h.root, "mismatched-before-kill.json"), observed)
			t.Fatal("authority does not equal submitted owner results")
		}
		wantApplied := 3
		if mode == "before" {
			wantApplied = 0
		}
		if mode == "partial" {
			wantApplied = 1
		}
		if evidence.Applied != wantApplied || len(evidence.Committed) != wantApplied {
			t.Fatal("wrong fault boundary commit count")
		}
		for i, unique := range crashUniqueIDs {
			row := evidence.Expected[unique]
			if i < wantApplied {
				if row.Revision != evidence.Before[unique].Revision+1 || row.State.Unit.Round != 2 {
					t.Fatal("wrong committed owner version/clock")
				}
			} else if row != evidence.Before[unique] {
				t.Fatal("uncommitted owner changed")
			}
		}
		if wantApplied == 3 && evidence.Expected[703].State.Charge != 4 {
			t.Fatal("pending cast was not charged exactly once")
		}
		if mode == "reply_lost" && (!evidence.LostReplyObserved || !evidence.OldRouteRejected) {
			t.Fatal("lost callback reply did not fence/close old route")
		}
		if mode == "wal_only" || mode == "checkpoint_lost" {
			if err := h.wal.Sync(t.Context()); err != nil {
				t.Fatal(err)
			}
			evidence.ExplicitWALSync = true
			if mode == "wal_only" {
				receiveOwner(t, h.fault.projectionEntered)
			} else {
				receiveOwner(t, h.fault.ackEntered)
			}
			if err := h.wal.Replay(t.Context(), func(nest.CommitFence, nest.CommitRecord) error { evidence.Unacked++; return nil }); err != nil {
				t.Fatal(err)
			}
			if evidence.Unacked < 3 {
				t.Fatal("missing unacknowledged owner records", evidence.Unacked)
			}
			for i, unique := range crashUniqueIDs {
				want := evidence.Before[unique]
				if mode == "checkpoint_lost" && i == 0 {
					want = evidence.Expected[unique]
				}
				h.assertRawMongo(t, want)
				evidence.MongoAtKill[unique] = want
			}
		} else {
			if err := h.runtime.Flush(t.Context()); err != nil {
				t.Fatal(err)
			}
			for unique, row := range evidence.Expected {
				h.assertRawMongo(t, row)
				evidence.MongoAtKill[unique] = row
			}
		}
		evidence.Request = last
		checkOwnerEvidenceRoundTrip(t, evidence.Before)
		checkOwnerEvidenceRoundTrip(t, evidence.Expected)
		checkOwnerEvidenceRoundTrip(t, evidence.MongoAtKill)
		writeOwnerJSON(t, filepath.Join(h.root, "barrier.json"), evidence)
		fmt.Println(ownerCrashPrefix + mode)
		// Parent kills this exact process only after observing the printed barrier.
		// No Runtime/WAL shutdown and no battle snapshot writer runs first.
		// reply_lost deliberately closes the fenced Session before this barrier.
		for {
			time.Sleep(time.Hour)
		}
	}
	session, err := h.owners.Open(t.Context(), crashUniqueIDs, func(_ context.Context, s *worldowners.Session) (func(), error) {
		units, charges, err := s.Inputs()
		if err != nil {
			return nil, err
		}
		campaign, err = ownerNewSkillCampaign(h.registry, b.Config{Workers: 2, CombatProfile: w.SkillCombatV2, Commit: func(ctx context.Context, change b.OwnerCommit) error {
			if !armed {
				return s.Commit(ctx, change)
			}
			current, err := h.settled.Read(ctx, int64(change.Before.ID))
			if err != nil {
				return err
			}
			last = state.CommitRequest{ExpectedRevision: current.Revision, Generation: current.State.Generation, Executor: current.State.Executor, Commit: change}
			if evidence.Applied == 0 && change.Before.ID != ids[0] {
				t.Fatal("fixture requires observed sorted owner commit order")
			}
			if mode == "before" {
				barrier()
			}
			if err = s.Commit(ctx, change); err != nil {
				return err
			}
			evidence.Applied++
			evidence.Committed = append(evidence.Committed, last)
			if mode == "partial" && evidence.Applied == 1 {
				barrier()
			}
			if mode == "reply_lost" && evidence.Applied == 3 {
				return errors.New("injected lost business callback reply after real settled commit")
			}
			return nil
		}}, units, charges)
		if err != nil {
			return nil, err
		}
		return campaign.Close, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	first, err := campaign.Step(t.Context(), b.Round{ID: "old.start", Number: 1, Casts: []w.Order{{Line: b.VolleyLine | 1, Slot: 1, Phase: w.Intercept, Source: ids[0], Target: ids[1]}}, Statuses: []w.StatusIntent{
		{ID: 1, Source: ids[1], Target: ids[0], Kind: w.EffectDOT, Amount: 9, Rounds: 4},
		{ID: 2, Source: ids[0], Target: ids[0], Kind: w.EffectShield, Amount: 4, Rounds: 2},
		{ID: 3, Source: ids[0], Target: ids[1], Kind: w.EffectDOT, Amount: 7, Rounds: 4},
		{ID: 4, Source: ids[1], Target: ids[1], Kind: w.EffectShield, Amount: 10, Rounds: 3},
		{ID: 5, Source: ids[0], Target: ids[2], Kind: w.EffectDOT, Amount: 5, Rounds: 5},
	}})
	if err != nil || len(first.Started) != 1 {
		t.Fatal("failed to establish paid cast and effects", err)
	}
	evidence.Before = readOwnerRows(t, h)
	for _, row := range evidence.Before {
		h.assertMongo(t, row)
	}
	if evidence.Before[701].State.Charge != 4 || evidence.Before[701].State.Unit.Shield != 4 || evidence.Before[702].State.Unit.Shield != 10 {
		t.Fatal("missing authoritative initial charge/shields")
	}
	armed = true
	if mode == "wal_only" {
		h.fault.holdProjection.Store(true)
	}
	if mode == "checkpoint_lost" {
		h.fault.holdAck.Store(true)
	}
	second, err := campaign.Step(t.Context(), b.Round{ID: "old.candidate", Number: 2, Casts: []w.Order{{Line: b.VolleyLine | 2, Slot: 1, Phase: w.Intercept, Source: ids[2], Target: ids[0]}}})
	if mode == "reply_lost" {
		if !errors.Is(err, b.ErrFenced) {
			t.Fatal("lost business reply did not fence", err)
		}
		evidence.LostReplyObserved = true
		if _, err = campaign.Step(t.Context(), b.Round{ID: "must-not-route", Number: 2}); !errors.Is(err, b.ErrFenced) {
			t.Fatal("failed campaign accepted another command", err)
		}
		if err = session.Close(); err != nil {
			t.Fatal(err)
		}
		if err = session.Commit(t.Context(), last.Commit); !errors.Is(err, state.ErrClosed) {
			t.Fatal("closed executor accepted late commit", err)
		}
		evidence.OldRouteRejected = true
	} else if err != nil || len(second.Released) != 1 || len(second.Started) != 1 {
		t.Fatal("second round did not produce expected settled effects/pending cast", err)
	}
	if evidence.Applied != 3 {
		t.Fatal("unexpected committed owner count", evidence.Applied)
	}
	barrier()
}
func verifyOwnerCrash(t *testing.T, mode string) {
	h := openOwnerFixture(t, "crash_"+mode)
	var evidence ownerCrashEvidence
	readOwnerJSON(t, filepath.Join(h.root, "barrier.json"), &evidence)
	if evidence.Mode != mode || evidence.WriterPID == os.Getpid() {
		t.Fatal("not an independent cold process")
	}
	if !reflect.DeepEqual(evidence.Expected, deriveOwnerExpected(t, evidence.Before, evidence.Committed)) {
		t.Fatal("saved expectation does not match committed requests")
	}
	got := readOwnerRows(t, h)
	if !reflect.DeepEqual(got, evidence.Expected) {
		writeOwnerJSON(t, filepath.Join(h.root, "mismatched-cold.json"), got)
		t.Fatal("recovered authority differs from acknowledged/explicitly synced business commits; actual values saved")
	}
	for _, row := range got {
		h.assertMongo(t, row)
	}
	if evidence.Applied > 0 {
		id := int64(evidence.Request.Commit.Before.ID)
		replay, err := h.settled.Commit(t.Context(), id, evidence.Request)
		if err != nil {
			t.Fatal("lost-reply replay failed", err)
		}
		var original state.Snapshot
		for _, row := range got {
			if row.State.Unit.ID == w.UnitID(id) {
				original = row
			}
		}
		if replay != original || !reflect.DeepEqual(readOwnerRows(t, h), got) {
			t.Fatal("business replay charged or advanced revision twice")
		}
	}
	baseline := uint64(1)
	if mode == "before" {
		baseline = 0
	}
	wantFresh := make([]w.Unit, 0, 3)
	localExpected := map[w.UnitID]w.Unit{}
	for _, unique := range crashUniqueIDs {
		unit := oracleRebase(t, got[unique].State.Unit, baseline)
		wantFresh = append(wantFresh, unit)
		localExpected[unit.ID] = unit
	}
	fresh, err := ownerNewPersistentSkillCampaign(t.Context(), h.registry, b.Config{Workers: 2, CombatProfile: w.SkillCombatV2}, crashUniqueIDs)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := fresh.Close(); err != nil {
			t.Error(err)
		}
	})
	if !reflect.DeepEqual(fresh.Units(), wantFresh) {
		t.Fatal("fresh encounter mutated HP/shield/effect state while rebasing")
	}
	claimed := readOwnerRows(t, h)
	for _, unique := range crashUniqueIDs {
		before, after := got[unique], claimed[unique]
		if after.State.Unit != before.State.Unit || after.State.Charge != before.State.Charge || after.Revision != before.Revision+1 || after.State.Generation != before.State.Generation+1 {
			t.Fatal("new claim changed business snapshot or failed generation/revision increment")
		}
	}
	stale := evidence.Request
	for _, row := range claimed {
		if row.State.Unit.ID == stale.Commit.Before.ID {
			stale.ExpectedRevision = row.Revision
		}
	}
	if _, err = h.settled.Commit(t.Context(), int64(stale.Commit.Before.ID), stale); !errors.Is(err, state.ErrGeneration) {
		t.Fatal("old-process request survived new generation", err)
	}
	if !reflect.DeepEqual(readOwnerRows(t, h), claimed) {
		t.Fatal("late rejected request changed authority")
	}
	next, err := fresh.NextRound()
	if err != nil || next != baseline+1 {
		t.Fatal("wrong fresh local clock", next, baseline, err)
	}
	// Two empty rounds cover both the old released cast and the new paid/pending
	// cast that would have released next. Construction/read themselves tick none.
	for round := next; round < next+2; round++ {
		before := readOwnerRows(t, h)
		result, err := fresh.Step(t.Context(), b.Round{ID: "fresh.only", Number: round})
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Started) != 0 || len(result.Released) != 0 {
			t.Fatal("old cast was restored")
		}
		if len(result.Outcomes) != 3 {
			t.Fatal("missing/extra fresh outcomes")
		}
		wanted := map[w.UnitID]w.Outcome{}
		for i, unique := range crashUniqueIDs {
			id := before[unique].State.Unit.ID
			wanted[id] = oracleEmptyRound(t, localExpected[id], round, []int64{9, 7, 5}[i])
		}
		for _, out := range result.Outcomes {
			want, ok := wanted[out.Unit.ID]
			if !ok {
				t.Fatal("unknown/repeated outcome")
			}
			assertOracleOutcome(t, out, want)
			localExpected[out.Unit.ID] = want.Unit
			delete(wanted, out.Unit.ID)
		}
		after := readOwnerRows(t, h)
		for _, unique := range crashUniqueIDs {
			a, z := before[unique], after[unique]
			if z.State.Charge != a.State.Charge || z.Revision != a.Revision+1 || z.State.Unit != localExpected[z.State.Unit.ID] || z.State.Unit.Round != round {
				t.Fatal("fresh authority differs from independent outcome/charge/revision oracle", unique)
			}
			h.assertMongo(t, z)
		}
	}
	if err := fresh.Close(); err != nil {
		t.Fatal(err)
	}
	final := readOwnerRows(t, h)
	checkOwnerEvidenceRoundTrip(t, final)
	writeOwnerJSON(t, filepath.Join(h.root, "after-fresh.json"), final)
	writeOwnerJSON(t, filepath.Join(h.root, "verified.json"), map[string]any{"mode": mode, "writer_pid": evidence.WriterPID, "verifier_pid": os.Getpid(), "committed_owners": evidence.Applied, "unacked_at_kill": evidence.Unacked, "explicit_test_wal_sync": evidence.ExplicitWALSync, "fresh_baseline": baseline, "fresh_rounds": 2, "authority_equal": true, "late_generation_rejected": true, "old_casts_restored": 0, "independent_empty_round_oracle": true, "rebased_ttl_preserved": true})
}
func coldCheckOwnerCrash(t *testing.T, mode string) {
	h := openOwnerFixture(t, "crash_"+mode)
	var want ownerRows
	readOwnerJSON(t, filepath.Join(h.root, "after-fresh.json"), &want)
	if got := readOwnerRows(t, h); !reflect.DeepEqual(got, want) {
		t.Fatal("second process restart changed fresh business result")
	}
	for _, row := range want {
		h.assertMongo(t, row)
	}
	writeOwnerJSON(t, filepath.Join(h.root, "coldcheck.json"), map[string]any{"mode": mode, "pid": os.Getpid(), "authority_equal": true})
}
