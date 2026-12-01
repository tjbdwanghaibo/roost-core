package engine

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	coredata "github.com/tjbdwanghaibo/roost-core/framework/dataengine"
	"github.com/tjbdwanghaibo/roost-core/framework/entity"
	"github.com/tjbdwanghaibo/roost-core/framework/nestwal"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// 229 是本包未使用的普通 kind，视图发布不注册 Remote 所有权。
const localViewEngineKind entity.EntityKind = 229

func localViewEngineRecord(t *testing.T) coredata.CommitRecord {
	t.Helper()
	entity.MustRegisterEntityKindDefs(entity.EntityKindDef{Kind: localViewEngineKind, Category: 1})
	id, err := entity.BuildEntityID(58001, localViewEngineKind)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := bson.Marshal(bson.M{"_id": id, "value": "frozen"})
	mutation := coredata.Mutation{Key: coredata.DocumentKey{Database: "game", Resource: "local_view", ID: id}, Kind: coredata.MutationPut, NextVersion: 1, Data: data}
	change := coredata.LocalViewChange{Document: mutation.Key, Version: 1, Snapshots: []entity.RemoteSnapshotRecord{{Key: entity.RemoteSnapshotKey{EntityID: id, Kind: localViewEngineKind, Scope: 31}, StateVersion: 1, MarkerEpoch: 1, RouteEpoch: 1, Schema: 32, Codec: 1, Full: true, Data: data, Checksum: entity.RemoteSnapshotChecksum(data)}}}
	payload, _ := json.Marshal(change)
	return coredata.CommitRecord{ID: coredata.TransactionID{15: 58}, Durability: coredata.DurabilityStrict, Mutations: []coredata.Mutation{mutation}, Effects: []coredata.Effect{{ID: "local-view-58", Topic: coredata.LocalViewTopic, Payload: payload}}}
}

func TestLocalViewMissingPublisherRejectedBeforeWAL(t *testing.T) {
	ctx := context.Background()
	store, _, _ := newMongoStoreTest(t)
	wal, err := nestwal.Open(nestwal.DefaultOptions(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	projector, err := NewProjector(wal, store, ProjectorOptions{ManualReplay: true, CloseWAL: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = projector.Close(ctx) })
	_, err = projector.Enqueue(ctx, localViewEngineRecord(t))
	if !errors.Is(err, coredata.ErrLocalViewPublisherRequired) {
		t.Fatalf("admission=%v", err)
	}
	if stats := wal.Stats(); stats.Admitted != 0 || stats.Appended != 0 {
		t.Fatalf("rejected view entered WAL: %+v", stats)
	}
}

type retryLocalViews struct {
	staged, published int
	fail              bool
}

func (p *retryLocalViews) StageLocalViews(context.Context, coredata.LocalViewChange) error {
	p.staged++
	return nil
}
func (p *retryLocalViews) PublishLocalViews(context.Context, coredata.LocalViewChange) error {
	if p.fail {
		return errors.New("injected mirror outage")
	}
	p.published++
	return nil
}

func TestLocalViewOutboxRetriesWithoutSendingBusinessEvent(t *testing.T) {
	ctx := context.Background()
	store, _, _ := newMongoStoreTest(t)
	views := &retryLocalViews{fail: true}
	store.SetLocalViews(views)
	record := localViewEngineRecord(t)
	if err := store.Project(ctx, record); err != nil {
		t.Fatal(err)
	}
	if views.staged != 1 || views.published != 0 {
		t.Fatal("projection published before outbox")
	}
	outbox, err := NewMongoOutboxStore(store)
	if err != nil {
		t.Fatal(err)
	}
	js := &recordingJetStream{}
	publisher := &jetStreamOutboxPublisher{client: js, prefix: "effects", localViews: views}
	worker, err := NewOutboxWorker(outbox, publisher, OutboxWorkerOptions{Owner: "views", RetryMin: time.Second, RetryMax: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(time.Second)
	worker.now = func() time.Time { return now }
	if n, err := worker.RunOnce(ctx); err != nil || n != 1 {
		t.Fatalf("first publish n=%d err=%v", n, err)
	}
	if stats := worker.Stats(); stats.PublishFailures != 1 || stats.Published != 0 {
		t.Fatalf("failure stats=%+v", stats)
	}
	views.fail = false
	now = now.Add(2 * time.Second)
	if n, err := worker.RunOnce(ctx); err != nil || n != 1 {
		t.Fatalf("retry n=%d err=%v", n, err)
	}
	if len(js.published) != 0 || views.published != 1 {
		t.Fatalf("business bus=%v mirror publishes=%d", js.published, views.published)
	}
	backlog, err := outbox.Backlog(ctx, now)
	if err != nil || backlog.Pending != 0 {
		t.Fatalf("outbox=%+v err=%v", backlog, err)
	}
}
