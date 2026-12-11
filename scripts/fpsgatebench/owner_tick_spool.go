package main

import (
	"encoding/csv"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	a "github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/infra/base/worker"
)

// Long windows retain no per-tick slice, not even during export. Each room
// has exactly one file, one serial core worker and this many reusable pages
// (including the current partial page and the page being written).
const ownerShortWindowSeconds = 60
const ownerTickPageRows = 64
const ownerTickPages = 8

var ownerTickHeader = []string{"tick", "sample_ns", "end_ns", "work_ns", "world_step_ns", "start_late_ns", "revision", "alive", "central_alive", "bolts", "events", "player_shots", "npc_shots", "moving_players", "moving_npcs", "world_rejected_player_inputs", "publication_queue_disconnects", "gate_closed", "gate_close_blocked", "source_ns", "source_mono_ns", "end_mono_ns"}

type ownerTickCSV struct {
	f   *os.File
	w   *csv.Writer
	dst string
}

func openTickCSV(dir string) (*ownerTickCSV, error) {
	f, err := os.CreateTemp(dir, ".owner-ticks-*") // 0600, unique to this room/run
	if err != nil {
		return nil, err
	}
	c := &ownerTickCSV{f, csv.NewWriter(f), filepath.Join(dir, "owner-ticks.csv")}
	if err := c.w.Write(ownerTickHeader); err != nil {
		return nil, c.finish(err)
	}
	return c, nil
}

func (c *ownerTickCSV) write(rows []ownerTick) error {
	for _, t := range rows {
		nums := [...]int64{int64(t.Tick), t.SampleNS, t.EndNS, t.WorkNS, t.WorldNS, t.StartLateNS, int64(t.Revision), int64(t.Alive), int64(t.CenterAlive), int64(t.Bolts), int64(t.Events), int64(t.PlayerShots), int64(t.NPCShots), int64(t.MovingPlayers), int64(t.MovingNPCs), int64(t.Rejects), int64(t.QueueDrops)}
		var line [22]string
		for i, v := range nums {
			line[i] = strconv.FormatInt(v, 10)
		}
		line[17], line[18] = strconv.FormatBool(t.GateClosed), strconv.FormatBool(t.GateCloseBlocked)
		line[19], line[20], line[21] = line[1], strconv.FormatInt(t.SourceMonoNS, 10), strconv.FormatInt(t.EndMonoNS, 10)
		if err := c.w.Write(line[:]); err != nil {
			return err
		}
	}
	c.w.Flush() // each completed page reaches the private file during the run
	return c.w.Error()
}

func (c *ownerTickCSV) finish(writeErr error) error {
	c.w.Flush()
	err := errors.Join(writeErr, c.w.Error(), c.f.Close())
	if err == nil {
		err = os.Rename(c.f.Name(), c.dst)
	}
	if err != nil {
		return fmt.Errorf("owner tick CSV: %w", errors.Join(err, os.Remove(c.f.Name())))
	}
	return nil
}

func ownerWriteTicks(dir string, rows []ownerTick) error {
	c, err := openTickCSV(dir)
	if err != nil {
		return err
	}
	return c.finish(c.write(rows))
}

type ownerTickPage struct {
	rows  [ownerTickPageRows]ownerTick
	n     int
	spool *ownerTickSpool
}

func (p *ownerTickPage) OnRelease() {
	p.n = 0
	p.spool.inUse.Add(-1)
	p.spool.free <- p // exactly one free slot per checked-out page
}

type ownerTickSpool struct {
	inUse   atomic.Int32
	peak    int32 // owner-thread high-water mark; read after sealing only
	free    chan *ownerTickPage
	current *ownerTickPage
	worker  *worker.Worker[*ownerTickPage]
	wg      sync.WaitGroup
	csv     *ownerTickCSV
	// Worker-only until Close+Wait; stop thread then owns the tail and file.
	written int
	err     error
	closed  bool // only the report/stop thread finalizes the spool
}

func (p *ownerTickSpool) open(dir string) error {
	p.csv, p.err = openTickCSV(dir)
	if p.err != nil {
		return p.err
	}
	p.free = make(chan *ownerTickPage, ownerTickPages)
	for range ownerTickPages {
		p.free <- &ownerTickPage{spool: p}
	}
	p.worker = worker.NewWorker("fpsgatebench.owner-ticks", 0, ownerTickPages, p.writePage)
	p.wg.Add(1)
	p.worker.Run(&p.wg)
	return nil
}

func (p *ownerTickSpool) writePage(page *ownerTickPage) {
	if p.err == nil {
		p.err = p.csv.write(page.rows[:page.n])
		if p.err == nil {
			p.written += page.n
		}
	}
}

// 世界线程只写自己的页；取不到空页立刻记录丢行，绝不等待或调用文件系统。
func (p *ownerTickSpool) offer(t ownerTick) (dropped uint64) {
	if p.current == nil {
		select {
		case p.current = <-p.free:
			p.peak = max(p.peak, p.inUse.Add(1))
		default:
			return 1
		}
	}
	page := p.current
	page.rows[page.n] = t
	page.n++
	if page.n == len(page.rows) {
		p.current = nil
		if !p.worker.TryCast(page) {
			dropped = uint64(page.n)
			page.OnRelease()
		}
	}
	return dropped
}

// Called only off the world thread, AFTER the owner has been sealed under its
// mutex. Drain accepted full pages in order, then write the unqueued tail; no
// reread, second file copy or length-dependent allocation on End/stop.
func (p *ownerTickSpool) finish(total int, dropped uint64) error {
	if !p.closed {
		p.closed = true
		if p.worker != nil {
			p.worker.Close()
			p.wg.Wait()
			if p.current != nil {
				p.writePage(p.current)
				p.current.OnRelease()
				p.current = nil
			}
			p.err = p.csv.finish(p.err)
		} else if p.err == nil {
			p.err = errors.New("owner tick spool not opened")
		}
	}
	// Recheck accounting even at a second report: if the wall clock re-enters
	// the source window after sealing, its rows were explicitly rejected.
	if dropped != 0 || p.written != total {
		return errors.Join(p.err, fmt.Errorf("owner tick spool: %d/%d rows flushed, %d overflow", p.written, total, dropped))
	}
	return p.err
}

const ownerBinNS int64 = 10_000 // 0.01 ms; upper edge, including the exact 0 bin
const ownerLastBin = 25_000     // through 250 ms, then a counted overflow bin

type ownerHistogram struct {
	bins    [ownerLastBin + 2]uint32
	n, over int
	maxNS   int64
}

func (h *ownerHistogram) add(ns int64) {
	i := min(int64(ownerLastBin+1), ns/ownerBinNS)
	if i <= ownerLastBin && ns%ownerBinNS != 0 {
		i++
	}
	h.bins[i]++
	h.n++
	h.maxNS = max(ns, h.maxNS)
	if ns > int64(time.Second)/a.SimHz {
		h.over++
	}
}

func (h *ownerHistogram) dist() ownerTimeDist {
	if h.n == 0 {
		return ownerTimeDist{}
	}
	q := func(p int) float64 {
		need := (h.n*p + 99) / 100
		for i, n := range h.bins {
			need -= int(n)
			if need <= 0 {
				if i > ownerLastBin {
					return float64(h.maxNS) / 1e6
				}
				return float64(min(h.maxNS, int64(i)*ownerBinNS)) / 1e6
			}
		}
		panic("owner timing histogram count mismatch")
	}
	return ownerTimeDist{q(50), q(99), float64(h.maxNS) / 1e6, h.over}
}
