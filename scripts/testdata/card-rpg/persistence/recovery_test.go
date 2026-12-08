package handler

import (
	"context"
	"encoding/json"
	"errors"
	db "example.com/card-rpg-practice/db"
	runentity "example.com/card-rpg-practice/game/entities/card_run"
	playerentity "example.com/card-rpg-practice/game/entities/player"
	sender "example.com/card-rpg-practice/game/handler/syncsender"
	"example.com/card-rpg-practice/game/modules/cardrpg"
	"fmt"
	"github.com/tjbdwanghaibo/roost-core/framework/configdata"
	coredata "github.com/tjbdwanghaibo/roost-core/framework/dataengine"
	"github.com/tjbdwanghaibo/roost-core/framework/dataengine/engine"
	"github.com/tjbdwanghaibo/roost-core/framework/entity"
	"github.com/tjbdwanghaibo/roost-core/framework/nest"
	"github.com/tjbdwanghaibo/roost-core/framework/nest/entitytimer"
	"github.com/tjbdwanghaibo/roost-core/framework/nestwal"
	"github.com/tjbdwanghaibo/roost-core/infra/base/clock"
	"github.com/tjbdwanghaibo/roost-core/infra/observe/metrics"
	fmongo "github.com/tjbdwanghaibo/roost-core/infra/storage/mongo"
	mongodriver "github.com/tjbdwanghaibo/roost-core/infra/storage/mongo/driver"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type cardNoEffects struct{}

func (cardNoEffects) Publish(context.Context, engine.OutboxItem) error {
	return errors.New("unexpected effect in local card RPG workflow")
}

type cardRuntime struct {
	runtime         *engine.Runtime
	projector       *engine.Projector
	scheduler       *nest.NestMgr
	access          *entity.ManagerAccess
	mongo           *mongodriver.Client
	database        string
	playerID, runID int64
	clock           atomic.Int64
	// 配置：卡牌规则与工程的表（道具、卡池、掉落、任务）同一个 Store，目录在本次 WAL 根下（子进程被 SIGKILL 不清理
	// t.TempDir，放在 WAL 根下由脚本成功后整体删除）。
	store   *configdata.Store
	catalog string
	rules   cardrpg.Rules
}

func openCardRuntime(t *testing.T, manual bool, now int64, catalog string) *cardRuntime {
	t.Helper()
	uri := os.Getenv("ROOST_DATAENGINE_IT_MONGO_URI")
	if uri == "" {
		t.Fatal("isolated Mongo replica set required")
	}
	// DAO 写逻辑库 db=main（骨架默认）；本次运行的唯一物理库经映射表给出，与进程的 dataengine.databases 同一条规则。
	if logical := db.NewPlayerDao().DbName(); logical != db.DatabaseMain {
		t.Fatalf("Player DAO logical database %q, want %q", logical, db.DatabaseMain)
	}
	database := os.Getenv("ROOST_CARD_RPG_DB")
	databases, _, err := coredata.NewDatabaseMap(coredata.DatabaseMapConfig{Declared: coredata.DeclaredDatabases(), Configured: map[string]string{db.DatabaseMain: database}})
	if err != nil {
		t.Fatal(err)
	}
	if database != os.Getenv("ROOST_CARD_RPG_DB") || !strings.HasPrefix(database, "roost_card_rpg_it_") {
		t.Fatal("refusing a database outside this consumer")
	}
	playerentity.RegisterEntity()
	runentity.RegisterEntity()
	RegisterCardRpgNestHandlers()
	RegisterTickCardRunTimerGenNestHandlers()
	RegisterEnterInitNestHandlers()
	h := &cardRuntime{database: database, catalog: filepath.Join(os.Getenv("ROOST_CARD_RPG_WAL"), catalog)}
	if err := os.MkdirAll(h.catalog, 0700); err != nil {
		t.Fatal(err)
	}
	h.store, h.rules = openCardCatalog(t, h.catalog, cardrpg.DemoRules())
	h.clock.Store(now)
	// handler 的 nowUnixMilli 与定时器 Tick 都取本条消息冻结的业务时间（fctx 读进程业务时钟），驱动的到期查询用 SetClock：
	// 两处读同一个 h.clock，测试拨 h.clock 就是拨业务时间。
	runentity.TimerDriver.SetClock(func() time.Time { return time.UnixMilli(h.clock.Load()) })
	clock.SetSource(func() time.Time { return time.UnixMilli(h.clock.Load()) })
	t.Cleanup(func() { clock.SetSource(nil) })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client, err := mongodriver.NewClient(fmongo.DefaultConfig(uri), mongodriver.IndexMigrationPolicy{})
	if err != nil {
		t.Fatal(err)
	}
	h.mongo = client
	t.Cleanup(func() { _ = client.Close(context.Background()) })
	if err := client.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	store, err := engine.NewMongoStore(client, engine.MongoStoreConfig{DefaultDatabase: database, Databases: databases})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.EnsureInfrastructure(ctx); err != nil {
		t.Fatal(err)
	}
	wal, err := nestwal.Open(nestwal.DefaultOptions(filepath.Join(os.Getenv("ROOST_CARD_RPG_WAL"), "wal")))
	if err != nil {
		t.Fatal(err)
	}
	projector, err := engine.NewProjector(wal, store, engine.ProjectorOptions{ManualReplay: manual})
	if err != nil {
		t.Fatal(err)
	}
	h.projector = projector
	outboxStore, err := engine.NewMongoOutboxStore(store)
	if err != nil {
		t.Fatal(err)
	}
	outbox, err := engine.NewOutboxWorker(outboxStore, cardNoEffects{}, engine.OutboxWorkerOptions{Owner: "card-rpg-practice"})
	if err != nil {
		t.Fatal(err)
	}
	h.access = entity.NewManagerAccess(entity.NewEntityManager())
	h.runtime, err = engine.NewRuntime(store, wal, projector, outbox, h.access, nil, nil, engine.PipelinedRuntimeConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.runtime.Start(ctx); err != nil {
		t.Fatal(err)
	}
	h.scheduler = nest.NewEngine(append(h.runtime.NestOptions(), nest.NestOptionWithGetter(h.access))...)
	if err := h.scheduler.Start(); err != nil {
		t.Fatal(err)
	}
	if err := runentity.TimerDriver.Bind(h.scheduler, func(id int64) entity.IThreadSafeEntity { return h.access.Manager().Get(id) }); err != nil {
		t.Fatal(err)
	}
	h.playerID, err = entity.BuildEntityID(81001, playerentity.EntityKindPlayer)
	if err != nil {
		t.Fatal(err)
	}
	h.runID, err = entity.BuildEntityID(82001, runentity.EntityKindCardRun)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.close(t) })
	return h
}
func (h *cardRuntime) close(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := h.scheduler.Shutdown(ctx); err != nil {
		t.Error(err)
	}
	if err := h.runtime.Shutdown(ctx); err != nil {
		t.Error(err)
	}
}

// cardTimerCounter 读 CardRun 驱动的一个 entitytimer 计数（进程内缺省注册表）；用前后差值判断循环投递了几次。
func cardTimerCounter(name string) int64 {
	var total int64
	for _, m := range metrics.Snapshot() {
		if m.Name == name && m.Labels["driver"] == runentity.TimerDriver.Name() {
			total += m.Value
		}
	}
	return total
}

// cardBarrier 是崩溃边界的事实：资产取模块状态（钱包、背包、体力的存值），Draw 是抽卡回执，重启后同键重放必须等于它。
type cardBarrier struct {
	BattleDigest             string
	Gems, Gold, Dust, Energy int64
	Draw                     cardrpg.DrawReceipt
	Unprojected              uint64
	TurnTimer                int64
}

// WAL 记录未投影时由父进程 SIGKILL 自己的子进程（业务命令 async：写进 WAL 文件后回复，进程被杀不丢）。新进程重放原 WAL、冷加载定时器、续战并重试领奖。
// 这里只覆盖已确认提交，不模拟磁盘断电或回复未知。
func TestCardRPGRealCrashRecovery(t *testing.T) {
	const baseNow int64 = 1800000000000
	if os.Getenv("ROOST_CARD_RPG_CHILD") == "verify" {
		h := openCardRuntime(t, false, baseNow+7200000, "catalog-verify")
		// 重启后卡池涨价：已成功的抽卡按回执重放，不按新价重扣。
		setCardDrawPrice(t, h.store, h.catalog, 99)
		ctx := context.Background()
		s := sender.NewCardRpgSender(h.scheduler)
		raw, err := os.ReadFile(filepath.Join(os.Getenv("ROOST_CARD_RPG_WAL"), "claimed.json"))
		if err != nil {
			t.Fatal(err)
		}
		var expected struct {
			Profile cardrpg.ProfileView
			Digest  string
		}
		if err := json.Unmarshal(raw, &expected); err != nil {
			t.Fatal(err)
		}
		view, err := s.Sync_CardProfile(ctx, h.playerID)
		if err != nil || !reflect.DeepEqual(view, expected.Profile) {
			t.Fatal("cold reward facts differ before retry", err)
		}
		run, err := h.access.Get(ctx, h.runID, entity.EntityCategoryWorld)
		if err != nil {
			t.Fatal(err)
		}
		b, err := cardrpg.DecodeBattle(run.(*runentity.CardRun).Dao().GetState())
		if err != nil || b.Digest() != expected.Digest || !b.Claimed || run.(*runentity.CardRun).Dao().GetTurnTimer() != 0 {
			t.Fatal("cold terminal / timer not retained", err)
		}
		for range 2 {
			if _, err := s.MultiSync_CardClaim(ctx, h.playerID, h.runID); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.Sync_CardDraw(ctx, h.playerID, "draw-1", 10); err != nil {
			t.Fatal(err)
		}
		view, err = s.Sync_CardProfile(ctx, h.playerID)
		if err != nil || !reflect.DeepEqual(view, expected.Profile) {
			t.Fatal("cold retry duplicated rewards / spend", err)
		}
		return
	}
	if os.Getenv("ROOST_CARD_RPG_CHILD") == "write" {
		h := openCardRuntime(t, true, baseNow, "catalog-write")
		ctx := context.Background()
		s := sender.NewCardRpgSender(h.scheduler)
		rules := h.rules
		for _, id := range []int64{h.playerID, h.runID} {
			kind := playerentity.EntityKindPlayer
			if id == h.runID {
				kind = runentity.EntityKindCardRun
			}
			if _, err := h.access.Create(&entity.EntityCreateParam{IsCreate: true, Id: id, Kind: kind}); err != nil {
				t.Fatal(err)
			}
		}
		// 建档走 enter：首次初始化的那笔事务里写初始卡组与初始资产（OnCardEnterFirst）。
		if _, err := sender.NewEnterInitSender(h.scheduler).Sync_EnterInit(ctx, h.playerID); err != nil {
			t.Fatal(err)
		}
		draw, err := s.Sync_CardDraw(ctx, h.playerID, "draw-1", 10)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Sync_CardManage(ctx, h.playerID, cardrpg.Manage{Seq: 1, Kind: "level", CardID: 1, Target: 2}, rules); err != nil {
			t.Fatal(err)
		}
		if _, err := s.MultiSync_CardStart(ctx, h.playerID, h.runID, 1, 1, rules); err != nil {
			t.Fatal(err)
		}
		h.clock.Add(1)
		if _, err := s.Sync_CardTurn(ctx, h.runID, h.playerID, cardrpg.TurnCommand{Seq: 1, ActorID: h.playerID, Kind: "guard"}); err != nil {
			t.Fatal(err)
		}
		player, err := h.access.Get(ctx, h.playerID, entity.EntityCategoryPlayer)
		if err != nil {
			t.Fatal(err)
		}
		run, err := h.access.Get(ctx, h.runID, entity.EntityCategoryWorld)
		if err != nil {
			t.Fatal(err)
		}
		a := readCardAssets(player.(*playerentity.Player))
		b, err := cardrpg.DecodeBattle(run.(*runentity.CardRun).Dao().GetState())
		if err != nil {
			t.Fatal(err)
		}
		stats := h.projector.Stats()
		if stats.Projected != 0 || stats.WALUnacked == 0 {
			t.Fatal("no unprojected WAL at crash boundary")
		}
		barrier := cardBarrier{b.Digest(), a.Items[cardrpg.ItemGems], a.Coins, a.Items[cardrpg.ItemDust], a.Stamina, draw, stats.WALUnacked, run.(*runentity.CardRun).Dao().GetTurnTimer()}
		raw, _ := json.Marshal(barrier)
		if err := os.WriteFile(filepath.Join(os.Getenv("ROOST_CARD_RPG_WAL"), "ready.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
		select {} // 父进程读到 barrier 后 SIGKILL；不会执行 Runtime / Nest cleanup。
	}
	root := os.Getenv("ROOST_CARD_RPG_WAL")
	if root == "" {
		t.Fatal("unique WAL directory required")
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(root, "child.log")
	out, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command(os.Args[0], "-test.run=^TestCardRPGRealCrashRecovery$", "-test.v", "-test.timeout=90s")
	child.Env = append(os.Environ(), "ROOST_CARD_RPG_CHILD=write")
	child.Stdout = out
	child.Stderr = out
	if err := child.Start(); err != nil {
		_ = out.Close()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { err := child.Wait(); _ = out.Close(); done <- err; close(done) }()
	t.Cleanup(func() {
		select {
		case <-done:
		default:
			_ = child.Process.Kill()
			<-done
		}
	})
	var raw []byte
	deadline := time.NewTimer(30 * time.Second)
	defer deadline.Stop()
	poll := time.NewTicker(25 * time.Millisecond)
	defer poll.Stop()
	for raw == nil {
		value, err := os.ReadFile(filepath.Join(root, "ready.json"))
		if err == nil {
			raw = value
			break
		}
		if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			log, _ := os.ReadFile(logPath)
			t.Fatalf("child failed before barrier: %v\n%s", err, log)
		case <-deadline.C:
			t.Fatal("child deadline: " + logPath)
		case <-poll.C:
		}
	}
	var barrier cardBarrier
	if err := json.Unmarshal(raw, &barrier); err != nil {
		t.Fatal(err)
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil {
		t.Fatal("child did not crash")
	}
	h := openCardRuntime(t, false, baseNow+3600000, "catalog-recover")
	ctx := context.Background()
	s := sender.NewCardRpgSender(h.scheduler)
	player, err := h.access.Get(ctx, h.playerID, entity.EntityCategoryPlayer)
	if err != nil {
		t.Fatal(err)
	}
	run, err := h.access.Get(ctx, h.runID, entity.EntityCategoryWorld)
	if err != nil {
		t.Fatal(err)
	}
	a := readCardAssets(player.(*playerentity.Player))
	b, err := cardrpg.DecodeBattle(run.(*runentity.CardRun).Dao().GetState())
	if err != nil {
		t.Fatal(err)
	}
	if b.Digest() != barrier.BattleDigest || b.NextSeq() != 2 || a.Items[cardrpg.ItemGems] != barrier.Gems || a.Coins != barrier.Gold || a.Items[cardrpg.ItemDust] != barrier.Dust || a.Stamina != barrier.Energy || run.(*runentity.CardRun).Dao().GetTurnTimer() != barrier.TurnTimer {
		t.Fatal("WAL recovery lost state / timer")
	}
	// 已确认抽卡与养成在新配置下重试，仍沿用原结果（gacha 回执固定成功结果；卡池涨价不重扣）；运行中关卡继续用旧配置。
	setCardDrawPrice(t, h.store, h.catalog, 99)
	patched := cardrpg.DemoRules()
	patched.Version = "cards-v2"
	patched.Heroes[0].Attack = 90
	if receipt, err := s.Sync_CardDraw(ctx, h.playerID, "draw-1", 10); err != nil || !reflect.DeepEqual(receipt, barrier.Draw) || readCardAssets(player.(*playerentity.Player)).Coins != barrier.Gold {
		t.Fatal("recovered draw rerolled / repriced", err)
	}
	if _, err := s.Sync_CardManage(ctx, h.playerID, cardrpg.Manage{Seq: 1, Kind: "level", CardID: 1, Target: 2}, patched); err != nil {
		t.Fatal(err)
	}
	// 冷加载时 Host 把存量最早期限报告给驱动索引。到这里投递循环还没启动，上面直接读 DAO 不会与 Tick 并发。
	if due, ok := runentity.TimerDriver.DueOf(run); !ok || due.UnixMilli() != b.State.Deadline {
		t.Fatalf("cold load did not report the stored turn deadline to the driver: due=%v ok=%v want=%d", due, ok, b.State.Deadline)
	}
	// 启动驱动自己的投递循环（与进程装配同一个入口），用例不调用 DeliverDue、不手发 Tick：循环发现已过期的回合，
	// 给这个实体投递一次加载后的补触发。离线一小时只补这一次，不追帧。业务时钟在两次推进之间冻结，循环按
	// MaxWait 重读时钟，所以“何时到期”完全由用例推进时钟决定。
	deliveredBefore, redeliveredBefore := cardTimerCounter(entitytimer.DeliveredMetric), cardTimerCounter(entitytimer.RedeliveredMetric)
	if err := runentity.TimerDriver.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := runentity.TimerDriver.Stop(stopCtx); err != nil {
			t.Error(err)
		}
	})
	// awaitLoopTurn 等循环投递的 Tick 跑完第 seq 条命令（超时），且提交后新期限重新进入索引、投递计数到 delivered。
	// 新期限在 Tick 提交后（nest.AfterCommit）报告、计数在投递准入之后才加，都可能略晚于读到的提交结果，所以有界轮询。
	awaitLoopTurn := func(seq uint64, delivered int64, firedAt int64) cardrpg.Battle {
		t.Helper()
		waitUntil := time.Now().Add(10 * time.Second)
		for {
			view, err := s.Sync_CardBattle(ctx, h.runID, h.playerID)
			if err != nil {
				t.Fatal(err)
			}
			if view.NextSeq > seq {
				break
			}
			if time.Now().After(waitUntil) {
				t.Fatalf("driver loop did not run turn %d (business time %d)", seq, h.clock.Load())
			}
			time.Sleep(10 * time.Millisecond)
		}
		b, err := cardrpg.DecodeBattle(run.(*runentity.CardRun).Dao().GetState())
		if err != nil {
			t.Fatal(err)
		}
		if b.NextSeq() != seq+1 || b.Log[seq-1].Command.Kind != "timeout" || b.State.Deadline != firedAt+cardrpg.TurnMillis || b.Rules.Version != "cards-v1" {
			t.Fatalf("turn %d: next=%d deadline=%d want %d: loop skipped / repeated turns or changed frozen rules", seq, b.NextSeq(), b.State.Deadline, firedAt+cardrpg.TurnMillis)
		}
		for {
			due, ok := runentity.TimerDriver.DueOf(run)
			got := cardTimerCounter(entitytimer.DeliveredMetric) - deliveredBefore
			if ok && due.UnixMilli() == b.State.Deadline && got == delivered {
				break
			}
			if got > delivered || time.Now().After(waitUntil) {
				t.Fatalf("after turn %d: due=%v ok=%v want %d; loop deliveries=%d want %d", seq, due, ok, b.State.Deadline, got, delivered)
			}
			time.Sleep(10 * time.Millisecond)
		}
		return b
	}
	// 加载后补触发：从当前业务时间（离线一小时之后）起算下一回合，循环只投递这一次。
	b = awaitLoopTurn(2, 1, h.clock.Load())
	// 下一个期限：业务时间直接推进到期限本身，循环（至多 MaxWait 后重读时钟）按时投递，这一回合从期限时刻起算；
	// 期限之前业务时间冻结，条目不会到期，计数也就不会多出一次。
	next := b.State.Deadline
	h.clock.Store(next)
	b = awaitLoopTurn(3, 2, next)
	if got := cardTimerCounter(entitytimer.RedeliveredMetric) - redeliveredBefore; got != 0 {
		t.Fatalf("driver redelivered %d ticks: a Tick commit did not report its next deadline", got)
	}
	if result := finishCardBattle(t, h.scheduler, h.runID, h.playerID, &h.clock); result.Status != "won" {
		t.Fatal("recovered battle did not win")
	}
	for range 3 {
		if _, err := s.MultiSync_CardClaim(ctx, h.playerID, h.runID); err != nil {
			t.Fatal(err)
		}
	}
	p, err := cardrpg.DecodeProfile(player.(*playerentity.Player).Dao().GetState())
	if err != nil {
		t.Fatal(err)
	}
	a = readCardAssets(player.(*playerentity.Player))
	if a.Items[cardrpg.ItemGems] != barrier.Gems || a.Coins != barrier.Gold+8 || a.Items[cardrpg.ItemDust] != barrier.Dust+1 || p.Wins != 1 || a.Receipts != 1 || len(p.Operations) != 1 || len(p.Runs) != 1 || !p.Runs[0].Claimed {
		t.Fatal("recovery repeated spend or rewards")
	}
	finalBattle, err := cardrpg.DecodeBattle(run.(*runentity.CardRun).Dao().GetState())
	if err != nil {
		t.Fatal(err)
	}
	view, err := s.Sync_CardProfile(ctx, h.playerID)
	if err != nil {
		t.Fatal(err)
	}
	expectedRaw, _ := json.Marshal(struct {
		Profile cardrpg.ProfileView
		Digest  string
	}{view, finalBattle.Digest()})
	if err := os.WriteFile(filepath.Join(root, "claimed.json"), expectedRaw, 0600); err != nil {
		t.Fatal(err)
	}
	// 先停投递循环再关 Nest：停机之后循环不能再向已关闭的引擎投递。
	if err := runentity.TimerDriver.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	h.close(t)
	verify := exec.Command(os.Args[0], "-test.run=^TestCardRPGRealCrashRecovery$", "-test.v", "-test.timeout=60s")
	verify.Env = append(os.Environ(), "ROOST_CARD_RPG_CHILD=verify")
	if output, err := verify.CombinedOutput(); err != nil {
		t.Fatalf("cold reward verification failed: %v\n%s", err, output)
	}
	if err := h.mongo.Database(h.database).Drop(ctx); err != nil {
		t.Fatal(err)
	}
	// add dao --entity 给本地实体写 dbscope=sid（v1.47.0 起）：这些 DAO 的文档在 <库>_<sid>，本用例的存储没有 sid（0）。
	if err := h.mongo.DatabaseForSid(h.database, 0).Drop(ctx); err != nil {
		t.Fatal(err)
	}
	t.Log(fmt.Sprintf("SIGKILL recovery: %d unprojected WAL records; draw/growth unchanged; driver loop delivered one overdue turn after cold load and the next turn at its deadline; won, claimed and retried after another process restart exactly once", barrier.Unprojected))
}
