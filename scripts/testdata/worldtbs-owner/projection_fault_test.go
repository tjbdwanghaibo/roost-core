package handler_test

import (
	"context"
	"sync"
	"sync/atomic"

	coredata "github.com/tjbdwanghaibo/roost-core/framework/dataengine"
	"github.com/tjbdwanghaibo/roost-core/framework/dataengine/engine"
	"github.com/tjbdwanghaibo/roost-core/framework/nest"
	"github.com/tjbdwanghaibo/roost-core/framework/nestwal"
)

// Only the projection/ack boundary is held. Actual Mongo, WAL, repository,
// transaction committer, entity DAO and generated business handlers are used.
type ownerProjectionFault struct {
	*engine.MongoStore
	holdProjection    atomic.Bool
	holdAck           atomic.Bool
	projectionEntered chan struct{}
	ackEntered        chan struct{}
	projectOnce       sync.Once
	ackOnce           sync.Once
}

func newOwnerProjectionFault(store *engine.MongoStore) *ownerProjectionFault {
	return &ownerProjectionFault{MongoStore: store, projectionEntered: make(chan struct{}), ackEntered: make(chan struct{})}
}
func (f *ownerProjectionFault) before(ctx context.Context) error {
	if !f.holdProjection.Load() {
		return nil
	}
	f.projectOnce.Do(func() { close(f.projectionEntered) })
	<-ctx.Done()
	return ctx.Err()
}
func (f *ownerProjectionFault) Project(ctx context.Context, record coredata.CommitRecord) error {
	if err := f.before(ctx); err != nil {
		return err
	}
	return f.MongoStore.Project(ctx, record)
}
func (f *ownerProjectionFault) ProjectBatch(ctx context.Context, records []coredata.CommitRecord) error {
	if err := f.before(ctx); err != nil {
		return err
	}
	return f.MongoStore.ProjectBatch(ctx, records)
}
func (f *ownerProjectionFault) ack(wal *nestwal.WAL) func(context.Context, nest.CommitFence) error {
	return func(ctx context.Context, fence nest.CommitFence) error {
		if !f.holdAck.Load() {
			return wal.Ack(ctx, fence)
		}
		f.ackOnce.Do(func() { close(f.ackEntered) })
		<-ctx.Done()
		return ctx.Err()
	}
}
