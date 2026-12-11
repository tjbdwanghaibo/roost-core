package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/navasset"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navbake"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navmanager"
)

type mapCheck struct {
	Revision uint64 `json:"revision"`
	Status   string `json:"status"`
	Corridor int    `json:"corridorLength"`
}

// The command waits for results because it is a diagnostic CLI, not a simulation tick.
func managedEdit(args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	fs := flag.NewFlagSet("edit", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	helper := fs.String("helper", "", "absolute trusted Recast helper path")
	remove := fs.String("remove", "", "remove geometry by id")
	put := fs.String("put", "", "add or replace geometry from an object JSON file")
	a := fs.String("from", "", "world XYZ")
	z := fs.String("to", "", "world XYZ")
	dy := fs.Float64("vertical", .5, "vertical tolerance")
	if e := fs.Parse(args[1:]); e != nil {
		return e
	}
	if fs.NArg() != 0 || *helper == "" || (*remove == "") == (*put == "") || *dy < 0 || math.IsInf(*dy, 0) || math.IsNaN(*dy) {
		return errors.New(usage)
	}
	from, e := point(*a)
	if e != nil {
		return e
	}
	to, e := point(*z)
	if e != nil {
		return e
	}
	f, e := os.Open(args[0])
	if e != nil {
		return e
	}
	src, e := navbake.Read(f)
	f.Close()
	if e != nil {
		return e
	}
	b := navbake.Backend{Executable: *helper}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	id := *remove
	var next *navbake.Object
	if *put != "" {
		file, e := os.Open(*put)
		if e != nil {
			return e
		}
		defer file.Close()
		if st, e := file.Stat(); e != nil || st.Size() > 32<<20 {
			return errors.New("unreadable/oversized replacement object")
		}
		var obj navbake.Object
		dec := json.NewDecoder(file)
		dec.DisallowUnknownFields()
		if e = dec.Decode(&obj); e != nil {
			return e
		}
		if dec.Decode(new(any)) != io.EOF {
			return errors.New("trailing object data")
		}
		id = obj.ID
		next = &obj
	}
	change, e := src.Change(id, next)
	if e != nil {
		return e
	}
	initial, e := b.Full(ctx, src)
	if e != nil {
		return e
	}
	mgr, e := navmanager.New(nil, navmanager.Options{InitialBake: initial})
	if e != nil {
		return e
	}
	defer mgr.Close()
	old := mgr.Pin()
	route := func(s *navmanager.Snapshot) (navmanager.RouteResult, error) {
		t, e := mgr.TryRoute(ctx, s, from, to, *dy)
		if e != nil {
			return navmanager.RouteResult{}, e
		}
		select {
		case r := <-t.Done:
			return r, nil
		case <-ctx.Done():
			return navmanager.RouteResult{}, ctx.Err()
		}
	}
	status := func(r navmanager.RouteResult) (mapCheck, error) {
		q := mapCheck{Revision: r.Snapshot.Revision(), Corridor: len(r.Path.Corridor)}
		switch {
		case r.Err == nil:
			q.Status = "complete"
		case errors.Is(r.Err, navasset.ErrNoPath):
			q.Status = "no_path"
		case errors.Is(r.Err, navasset.ErrOutsideMesh):
			q.Status = "outside_mesh"
		case errors.Is(r.Err, navasset.ErrAmbiguous):
			q.Status = "ambiguous_height"
		default:
			return q, r.Err
		}
		return q, nil
	}
	prev, e := route(old)
	if e != nil {
		return e
	}
	prevCheck, e := status(prev)
	if e != nil {
		return e
	}
	task, e := mgr.TryRebuild(ctx, old, func(c context.Context, base *navmanager.Snapshot) (navmanager.Candidate, error) {
		state, x := b.Update(c, base.Bake(), change)
		return navmanager.Candidate{Bake: state}, x
	})
	if e != nil {
		return e
	}
	r := <-task.Done
	if r.Err != nil {
		return r.Err
	}
	fresh := mgr.Pin()
	if r.Published != fresh {
		return fmt.Errorf("unexpected concurrent publisher")
	}
	retained, e := route(old)
	if e != nil {
		return e
	}
	after, e := route(fresh)
	if e != nil {
		return e
	}
	postCheck, e := status(after)
	if e != nil {
		return e
	}
	retCheck, e := status(retained)
	if e != nil {
		return e
	}
	return output(out, struct {
		Object        string   `json:"editedObject"`
		Before        mapCheck `json:"before"`
		After         mapCheck `json:"after"`
		Pinned        mapCheck `json:"oldTickAfterPublish"`
		StaleAccepted bool     `json:"oldResultAcceptedByNewTick"`
		Full, Update  navbake.Stats
	}{id, prevCheck, postCheck, retCheck, prev.Matches(fresh, prev.RequestID), initial.Stats(), fresh.Bake().Stats()})
}
