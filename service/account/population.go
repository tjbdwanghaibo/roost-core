package account

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// PopulationCounts is one Redis observation, not one counter shared by all games or servers.
// Absence from Roles is unknown. An observed zero is represented by a present zero entry.
type PopulationCounts struct {
	Registered      int64
	RegisteredKnown bool
	Roles           map[int32]int64
	AsOfUnixMilli   int64
}

type PopulationStore interface {
	ReadPopulation(ctx context.Context, game string, sids []int32, mode string) (PopulationCounts, error)
	RefreshPopulation(ctx context.Context, game string, sids []int32) (PopulationCounts, error)
}

type LiveOnlineReader interface {
	ReadOnline(ctx context.Context, sid int32, owner string) (count int, known bool, err error)
}

type SIDCount struct {
	ServerID      int32 `json:"server_id"`
	Count         int64 `json:"count"`
	Known         bool  `json:"known"`
	AsOfUnixMilli int64 `json:"as_of_unix_ms,omitempty"`
}

type PopulationView struct {
	Mode            string     `json:"mode"`
	Registered      int64      `json:"registered"`
	RegisteredKnown bool       `json:"registered_known"`
	AsOfUnixMilli   int64      `json:"as_of_unix_ms,omitempty"`
	BoundRoles      []SIDCount `json:"bound_roles"`
	Online          []SIDCount `json:"online"`
}

func validateOperatorTags(tags []string) error {
	if len(tags) > MaxPresenceTags {
		return fmt.Errorf("%w: too many operator tags", ErrServerInvalid)
	}
	for i, t := range tags {
		if t == "" || !utf8.ValidString(t) || len(t) > MaxPresenceTagBytes || strings.TrimSpace(t) != t || strings.IndexFunc(t, unicode.IsControl) >= 0 || slices.Contains(tags[:i], t) {
			return fmt.Errorf("%w: invalid or duplicate operator tag", ErrServerInvalid)
		}
	}
	return nil
}

func populationSIDs(ids []int32) ([]int32, error) {
	if len(ids) > MaxServers {
		return nil, fmt.Errorf("%w: too many population sids", ErrRangeInvalid)
	}
	out := slices.Clone(ids)
	slices.Sort(out)
	out = slices.Compact(out)
	if len(out) > 0 && out[0] <= 0 {
		return nil, fmt.Errorf("%w: nonpositive population sid", ErrServerInvalid)
	}
	return out, nil
}

func (s *Service) populationGame(game string) (string, error) {
	if len(s.games) != 0 {
		return s.loginGame(game)
	}
	// A local, read-only accountctl has no login game table; it must explicitly name the game.
	if !gameNamePattern.MatchString(game) {
		return "", ErrGameInvalid
	}
	return game, nil
}

// QueryPopulation does not expose identities. Registered counts game accounts; BoundRoles count
// published characters on their original/current binding SID, not the alias host's online seats.
// Statistics are advisory: an unavailable source leaves only its observations unknown. Neither
// a missing runtime nor an expired sample turns an open, reachable server into an empty server.
func (s *Service) QueryPopulation(ctx context.Context, game string, boundSIDs, servingSIDs []int32, mode string) (PopulationView, error) {
	if mode != "periodic" && mode != "live" {
		return PopulationView{}, fmt.Errorf("%w: population mode must be periodic or live", ErrRangeInvalid)
	}
	var err error
	if game, err = s.populationGame(game); err != nil {
		return PopulationView{}, err
	}
	if boundSIDs, err = populationSIDs(boundSIDs); err != nil {
		return PopulationView{}, err
	}
	if servingSIDs, err = populationSIDs(servingSIDs); err != nil {
		return PopulationView{}, err
	}
	view := PopulationView{Mode: mode, BoundRoles: make([]SIDCount, len(boundSIDs)), Online: make([]SIDCount, len(servingSIDs))}
	// The runtime and registration observations have independent sources and deadlines. Do not
	// spend two RPC deadlines in series or discard healthy online samples if Redis is slow.
	var workers sync.WaitGroup
	if len(servingSIDs) > 0 && ctx.Err() == nil {
		workers.Add(1)
		go func() { defer workers.Done(); s.readServingCounts(ctx, mode, servingSIDs, view.Online) }()
	}
	var counts PopulationCounts
	if backend := s.cfg.Population; backend != nil {
		readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		c, e := backend.ReadPopulation(readCtx, game, boundSIDs, mode)
		cancel()
		// Keep the original timestamp even for a stale periodic observation. Never label it fresh.
		if e == nil {
			view.AsOfUnixMilli = c.AsOfUnixMilli
			if mode == "live" || (c.AsOfUnixMilli > 0 && s.cfg.SystemNow().Sub(time.UnixMilli(c.AsOfUnixMilli)) <= 3*s.cfg.PopulationRefreshInterval) {
				counts = c
			}
		}
	}
	if counts.RegisteredKnown && counts.Registered >= 0 {
		view.RegisteredKnown = true
		view.Registered = counts.Registered
	}
	for i, id := range boundSIDs {
		n, ok := counts.Roles[id]
		view.BoundRoles[i].ServerID = id
		if ok && n >= 0 {
			view.BoundRoles[i].Known = true
			view.BoundRoles[i].Count = n
			view.BoundRoles[i].AsOfUnixMilli = counts.AsOfUnixMilli
		}
	}
	workers.Wait()
	return view, ctx.Err()
}

func (s *Service) readServingCounts(ctx context.Context, mode string, servingSIDs []int32, online []SIDCount) {
	for i, id := range servingSIDs {
		online[i].ServerID = id
	}
	readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	list := s.ListServerPresence
	if mode == "live" {
		if authority, ok := s.presence.(interface {
			ListEndpoints(context.Context) ([]ServerPresence, error)
		}); ok {
			list = authority.ListEndpoints
		}
	}
	entries, e := list(readCtx)
	if e != nil {
		return
	}
	current := make(map[int32]ServerPresence, len(entries))
	for _, v := range entries {
		current[v.ServerID] = v
	}
	if mode == "periodic" {
		for i, id := range servingSIDs {
			v := current[id]
			if v.LoadKnown {
				online[i] = SIDCount{ServerID: id, Count: int64(v.Load), Known: true, AsOfUnixMilli: v.SampledAtUnixMilli}
			}
		}
		return
	}
	if s.cfg.LiveOnline == nil {
		return
	}
	// Limited both per query and across callers. A missing instance must not serialize a full
	// directory of per-instance timeouts. Each slot is written by exactly one worker.
	jobs := make(chan int, len(servingSIDs))
	for i, id := range servingSIDs {
		if current[id].Owner != "" {
			jobs <- i
		}
	}
	close(jobs)
	var wg sync.WaitGroup
	for range min(8, len(jobs)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				if readCtx.Err() != nil {
					return
				}
				select {
				case s.liveSlots <- struct{}{}:
				case <-readCtx.Done():
					return
				}
				v := current[servingSIDs[i]]
				one, stop := context.WithTimeout(readCtx, 300*time.Millisecond)
				n, known, e := s.cfg.LiveOnline.ReadOnline(one, v.ServerID, v.Owner)
				if one.Err() != nil {
					known = false
				}
				stop()
				<-s.liveSlots
				if e == nil && known && n >= 0 {
					online[i] = SIDCount{ServerID: v.ServerID, Count: int64(n), Known: true, AsOfUnixMilli: s.cfg.SystemNow().UnixMilli()}
				}
			}
		}()
	}
	wg.Wait()
	// The nominated runtime may have lost its lease during the request. Confirm the same owner
	// still advertises that SID before passing its observation to server selection.
	if slices.ContainsFunc(online, func(v SIDCount) bool { return v.Known }) {
		check, stop := context.WithTimeout(ctx, 300*time.Millisecond)
		verify, err := list(check)
		stop()
		owners := make(map[int32]string, len(verify))
		if err == nil {
			for _, v := range verify {
				owners[v.ServerID] = v.Owner
			}
		}
		for i, v := range online {
			if v.Known && owners[v.ServerID] != current[v.ServerID].Owner {
				online[i] = SIDCount{ServerID: v.ServerID}
			}
		}
	}
}

// EnsurePopulationReady is the owner startup gate, before publishing the service to writers.
// A shared baseline is required: an existing database is not certified empty by default.
func (s *Service) EnsurePopulationReady(ctx context.Context) error {
	if backend, ok := s.cfg.Population.(PopulationInitializer); ok {
		_, err := backend.EnsurePopulationReady(ctx)
		return err
	}
	return nil // memory/test implementations can be ready by construction.
}

// RebuildPopulation rebuilds only derived Redis indexes under their write fence. It is not an
// Accounts RPC. Operators must quiesce account/role writers first, including old binaries.
func (s *Service) RebuildPopulation(ctx context.Context) error {
	backend, ok := s.cfg.Population.(interface{ RebuildPopulation(context.Context) error })
	if !ok {
		return fmt.Errorf("account: population backend does not support offline rebuild")
	}
	return backend.RebuildPopulation(ctx)
}

// RefreshPopulationSnapshot is an administrative operation, not an Accounts RPC.
func (s *Service) RefreshPopulationSnapshot(ctx context.Context, game string) (PopulationCounts, error) {
	selected, err := s.populationGame(game)
	if err != nil {
		return PopulationCounts{}, err
	}
	if s.cfg.Population == nil {
		return PopulationCounts{}, fmt.Errorf("account: no population store")
	}
	list, err := s.ListServers(ctx)
	if err != nil {
		return PopulationCounts{}, err
	}
	ids := make([]int32, 0, len(list))
	for _, v := range list {
		ids = append(ids, v.ID)
	}
	return s.cfg.Population.RefreshPopulation(ctx, selected, ids)
}

func (s *Service) refreshPopulationLoop(ctx context.Context) {
	interval := s.cfg.PopulationRefreshInterval
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		for _, game := range s.Games() {
			if ctx.Err() != nil {
				return
			}
			one, done := context.WithTimeout(ctx, min(interval, 10*time.Second))
			_, err := s.RefreshPopulationSnapshot(one, game)
			done()
			if err != nil && ctx.Err() == nil {
				slog.Warn("account: population snapshot refresh failed", "game", game, "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
