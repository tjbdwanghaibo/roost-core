package handler

import (
	"context"
	"errors"
	state "example.com/worldtbs-owner-check/game/modules/worldtbsstate"
	"example.com/worldtbs-owner-check/game/view"
	"github.com/tjbdwanghaibo/roost-core/framework/entity"
	"github.com/tjbdwanghaibo/roost-core/framework/nest"
)

var WorldTbsOwnerProbeRejected = errors.New("test: reject after actual owner setters")
var WorldTbsOwnerProbeName = nest.NewHandlerName("test_worldtbs_owner_atomic_rollback")

// Only compiled in the integration test binary. The normal generated handler
// executes in the actual Nest transaction; failure follows its real DAO setter.
func RegisterWorldTbsOwnerAtomicProbe(mgr *nest.NestMgr) error {
	if err := mgr.RegisterHandlerWithMeta(WorldTbsOwnerProbeName, func(es []entity.IThreadSafeEntity, params []any, _ ...nest.HandlerOption) (any, error) {
		target, ok := es[0].(view.WorldTbsOwnerEntity)
		if !ok {
			return nil, nest.ErrEntityTypeMismatch
		}
		req, ok := params[0].(state.CommitRequest)
		if !ok {
			return nil, state.ErrInvalid
		}
		if _, err := handlerWorldTbsOwnerCommit(target, req); err != nil {
			return nil, err
		}
		return nil, WorldTbsOwnerProbeRejected
	}, nest.HandlerMeta{Rollback: nest.RollbackUndo, Durability: nest.DurabilityAsync}); err != nil {
		return err
	}
	return mgr.RegisterHandlerWithMeta(WorldTbsOwnerHoldName, func(es []entity.IThreadSafeEntity, params []any, _ ...nest.HandlerOption) (any, error) {
		gate := params[1].(*WorldTbsOwnerHold)
		defer close(gate.Completed)
		close(gate.Entered)
		<-gate.Release
		return handlerWorldTbsOwnerCommit(es[0].(view.WorldTbsOwnerEntity), params[0].(state.CommitRequest))
	}, nest.HandlerMeta{Rollback: nest.RollbackUndo, Durability: nest.DurabilityAsync})
}

var WorldTbsOwnerHoldName = nest.NewHandlerName("test_worldtbs_owner_settled_cancel")

type WorldTbsOwnerHold struct{ Entered, Release, Completed chan struct{} }
type worldTbsHeldRequester struct {
	mgr  *nest.NestMgr
	gate *WorldTbsOwnerHold
}

func (r worldTbsHeldRequester) RequestSettled(ctx context.Context, name nest.HandlerName, id int64, params nest.Params, opts ...nest.SendOpt) (any, error) {
	if name != handlerNameWorldTbsOwnerCommit {
		return nil, state.ErrInvalid
	}
	return r.mgr.RequestSettled(ctx, WorldTbsOwnerHoldName, id, append(params, r.gate), opts...)
}

// Redirect only the test alias. The production WorldTbsSettled.Commit wrapper,
// actual RequestSettled, transaction, DAO setter and business handler all run.
func NewWorldTbsHeldClient(mgr *nest.NestMgr, gate *WorldTbsOwnerHold) (*WorldTbsSettled, error) {
	return NewWorldTbsSettled(worldTbsHeldRequester{mgr, gate})
}
