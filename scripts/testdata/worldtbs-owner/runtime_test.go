package handler_test

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	db "example.com/worldtbs-owner-check/db"
	owner "example.com/worldtbs-owner-check/game/entities/world_tbs_owner"
	"example.com/worldtbs-owner-check/game/handler"
	"example.com/worldtbs-owner-check/game/modules/skillbook"
	"example.com/worldtbs-owner-check/game/modules/worldowners"
	state "example.com/worldtbs-owner-check/game/modules/worldtbsstate"
	registrygen "example.com/worldtbs-owner-check/internal/registry"
	"github.com/spf13/viper"
	"github.com/tjbdwanghaibo/roost-core/framework/app"
	coredata "github.com/tjbdwanghaibo/roost-core/framework/dataengine"
	"github.com/tjbdwanghaibo/roost-core/framework/dataengine/engine"
	"github.com/tjbdwanghaibo/roost-core/framework/entity"
	"github.com/tjbdwanghaibo/roost-core/framework/nest"
	"github.com/tjbdwanghaibo/roost-core/framework/nestwal"
	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
	fmongo "github.com/tjbdwanghaibo/roost-core/infra/storage/mongo"
	"github.com/tjbdwanghaibo/roost-core/infra/storage/mongo/driver"
	"github.com/tjbdwanghaibo/roost-core/wiring/mods"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type ownerNoEffects struct{}

func (ownerNoEffects) Publish(context.Context, engine.OutboxItem) error {
	return errors.New("unexpected business effect")
}

// Exposes an actual started Runtime, not a replacement committer/store.
type ownerRuntimeCapability struct{ runtime *engine.Runtime }

func (p ownerRuntimeCapability) Runtime() *engine.Runtime { return p.runtime }

type ownerFixture struct {
	runtime   *engine.Runtime
	wal       *nestwal.WAL
	fault     *ownerProjectionFault
	scheduler *nest.NestMgr
	access    *entity.ManagerAccess
	mongo     *driver.Client
	registry  *app.Registry
	owners    *worldowners.Coordinator
	settled   *handler.WorldTbsSettled
	database  string
	root      string
	stopBook  func(context.Context) error
	closeOnce sync.Once
	// Only the panic-closer test may set this: its synthetic controller starts no
	// workers. After proving failed admission retains ownership, the fixture can
	// tear down its own test Runtime directly. Production has no such escape.
	syntheticCloserFailure bool
}

func requireOwnerEnvironment(t *testing.T, scenario string) (string, string, string) {
	t.Helper()
	if os.Getenv("ROOST_WORLDTBS_REAL") != "1" {
		t.Skip("real isolated Mongo/WAL test; run test-worldtbs-owner-generated.sh with ROOST_WORLDTBS_REAL=1")
	}
	uri := os.Getenv("ROOST_DATAENGINE_IT_MONGO_URI")
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "mongodb" || (u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost" && u.Hostname() != "::1") || u.Query().Get("replicaSet") == "" {
		t.Fatal("local isolated Mongo replica-set URI is required (not printed)")
	}
	database := os.Getenv("ROOST_WORLDTBS_DB") + "_" + scenario
	if !strings.HasPrefix(database, "roost_worldtbs_it_") || len(database) > 60 {
		t.Fatal("refuse non-isolated/long database name")
	}
	root := os.Getenv("ROOST_WORLDTBS_WAL")
	if root == "" {
		t.Fatal("explicit WAL evidence root is required")
	}
	return uri, database, filepath.Join(root, scenario)
}
func openOwnerFixture(t *testing.T, scenario string) *ownerFixture {
	return openOwnerFixtureMode(t, scenario, false)
}
func openOwnerFixtureMode(t *testing.T, scenario string, faults bool) *ownerFixture {
	t.Helper()
	uri, database, root := requireOwnerEnvironment(t, scenario)
	if err := registrygen.RegisterAll(); err != nil {
		t.Fatal(err)
	}
	if db.NewWorldTbsOwnerDao().DbName() != db.DatabaseMain {
		t.Fatal("owner must retain its declared logical database")
	}
	databases, _, err := coredata.NewDatabaseMap(coredata.DatabaseMapConfig{Declared: coredata.DeclaredDatabases(), Configured: map[string]string{db.DatabaseMain: database}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	mongo, err := driver.NewClient(fmongo.DefaultConfig(uri), driver.IndexMigrationPolicy{})
	if err != nil {
		t.Fatal(err)
	}
	h := &ownerFixture{mongo: mongo, database: database, root: root}
	t.Cleanup(func() { h.close(t) })
	if err = mongo.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	store, err := engine.NewMongoStore(mongo, engine.MongoStoreConfig{DefaultDatabase: database, Databases: databases})
	if err != nil {
		t.Fatal(err)
	}
	if err = store.EnsureInfrastructure(ctx); err != nil {
		t.Fatal(err)
	}
	wal, err := nestwal.Open(nestwal.DefaultOptions(filepath.Join(root, "wal")))
	if err != nil {
		t.Fatal(err)
	}
	h.wal = wal
	var projectionStore engine.ProjectionStore = store
	optionsProjector := engine.ProjectorOptions{}
	if faults {
		h.fault = newOwnerProjectionFault(store)
		projectionStore = h.fault
		optionsProjector.ProjectionWorkers = 1
		optionsProjector.CheckpointRecords = 1
		optionsProjector.ReplayBatchRecords = 1
	}
	projector, err := engine.NewProjector(wal, projectionStore, optionsProjector)
	if err != nil {
		_ = wal.Close(context.Background())
		t.Fatal(err)
	}
	if faults {
		projector.OverrideAck(h.fault.ack(wal))
	} // installed before Runtime.Start, never swapped while running
	outboxStore, err := engine.NewMongoOutboxStore(store)
	if err != nil {
		t.Fatal(err)
	}
	outbox, err := engine.NewOutboxWorker(outboxStore, ownerNoEffects{}, engine.OutboxWorkerOptions{Owner: "worldtbs-owner-real"})
	if err != nil {
		t.Fatal(err)
	}
	h.access = entity.NewManagerAccess(entity.NewEntityManager())
	h.runtime, err = engine.NewRuntime(store, wal, projector, outbox, h.access, nil, nil, engine.PipelinedRuntimeConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if err = h.runtime.Start(ctx); err != nil {
		t.Fatal(err)
	}
	options := append(h.runtime.NestOptions(), nest.NestOptionWithGetter(h.access), nest.NestOptionWithWorkerPools(nest.WorkerPoolConfig{Workers: 2, QueueCap: 64}, nest.WorkerPoolConfig{}, nest.WorkerPoolConfig{}))
	h.scheduler = nest.NewEngine(options...)
	h.registry = app.NewRegistry(viper.New())
	if err = h.registry.RegisterBatch(app.Capability{Name: mods.ModNest, Value: h.scheduler}, app.Capability{Name: mods.ModEntityRuntime, Value: h.access}, app.Capability{Name: mods.ModDataEngine, Value: ownerRuntimeCapability{h.runtime}}); err != nil {
		t.Fatal(err)
	}
	// The same generated ownership Mod that real bootstrap uses, not handwritten
	// substitutes for the module's four generated invoke functions or metadata.
	owned := registrygen.NewOwnedNestHandlersMod("game")
	if err = owned.Init(viper.New()); err != nil {
		t.Fatal(err)
	}
	if err = owned.Provide(h.registry); err != nil {
		t.Fatal(err)
	}
	if err = handler.RegisterWorldTbsOwnerAtomicProbe(h.scheduler); err != nil {
		t.Fatal(err)
	}
	if err = h.scheduler.Start(); err != nil {
		t.Fatal(err)
	}
	h.stopBook, err = skillbook.Start(h.registry)
	if err != nil {
		t.Fatal(err)
	}
	h.owners, err = worldowners.FromRegistry(h.registry)
	if err != nil {
		t.Fatal(err)
	}
	same, err := worldowners.FromRegistry(h.registry)
	if err != nil || same != h.owners {
		t.Fatal("coordinator is not shared", err)
	}
	h.settled, err = handler.NewWorldTbsSettled(h.scheduler)
	if err != nil {
		t.Fatal(err)
	}
	return h
}
func (h *ownerFixture) close(t *testing.T) {
	t.Helper()
	h.closeOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if h.registry != nil {
			if err := app.CloseRegisteredIngress(ctx, h.registry); err != nil && !h.syntheticCloserFailure {
				t.Error(err)
				return
			}
		}
		if h.stopBook != nil {
			if err := h.stopBook(ctx); err != nil {
				t.Error(err)
			}
		}
		if h.scheduler != nil {
			if err := h.scheduler.Shutdown(ctx); err != nil {
				t.Error(err)
				return
			}
		}
		if h.runtime != nil {
			if err := h.runtime.Shutdown(ctx); err != nil {
				t.Error(err)
				return
			}
		}
		if h.mongo != nil {
			if err := h.mongo.Close(ctx); err != nil {
				t.Error(err)
			}
		}
	})
}
func ownerUnit(t *testing.T, unique int64, faction int32) w.Unit {
	t.Helper()
	id, err := worldowners.EntityID(unique)
	if err != nil {
		t.Fatal(err)
	}
	return w.Unit{ID: w.UnitID(id), Zone: w.ZoneID(faction), Epoch: 1, HP: 1000, Power: 7, Faction: faction, Actions: 2, Counter: 1}
}
func (h *ownerFixture) bootstrap(t *testing.T, unique int64, faction int32, charge int64) state.Snapshot {
	t.Helper()
	row, err := h.owners.Bootstrap(t.Context(), unique, state.BootstrapRequest{Key: fmt.Sprintf("unit.initial.%d", unique), Unit: ownerUnit(t, unique, faction), Charge: charge})
	if err != nil {
		t.Fatal(err)
	}
	return row
}
func (h *ownerFixture) read(t *testing.T, unique int64) state.Snapshot {
	t.Helper()
	row, err := h.owners.Read(t.Context(), unique)
	if err != nil {
		t.Fatal(err)
	}
	return row
}
func (h *ownerFixture) claim(t *testing.T, unique int64, token string) state.Snapshot {
	t.Helper()
	row := h.read(t, unique)
	next, err := h.settled.Claim(t.Context(), int64(row.State.Unit.ID), state.ClaimRequest{ExpectedRevision: row.Revision, Executor: token})
	if err != nil {
		t.Fatal(err)
	}
	return next
}
func (h *ownerFixture) assertMongo(t *testing.T, row state.Snapshot) {
	t.Helper()
	if err := h.runtime.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	h.assertRawMongo(t, row)
}
func (h *ownerFixture) assertRawMongo(t *testing.T, row state.Snapshot) {
	t.Helper()
	var doc struct {
		State   string `bson:"state_v1"`
		Version uint64 `bson:"_version"`
		Schema  uint32 `bson:"_schema"`
	}
	// Generated owner DAO is server-scoped. This isolated Runtime has sid=0.
	if err := h.mongo.DatabaseForSid(h.database, 0).Collection("world_tbs_owner").FindOne(t.Context(), bson.M{"_id": int64(row.State.Unit.ID)}, &doc); err != nil {
		t.Fatal(err)
	}
	saved, err := state.Decode(doc.State)
	if err != nil || saved != row.State || doc.Version != row.Revision || doc.Schema != 1 {
		t.Fatalf("Mongo state/revision/schema mismatch: version=%d want=%d schema=%d err=%v", doc.Version, row.Revision, doc.Schema, err)
	}
}

var _ = owner.EntityKindWorldTbsOwner
