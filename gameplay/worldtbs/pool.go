package worldtbs

import (
	"container/list"
	"context"
	"fmt"
	"sync"
)

// 两层就绪队列：先轮转 run，再轮转区。没有“预留空闲核”；即便只有
// 一个城市可算，也可占满全部 compute worker。有新组就绪时从下一轮参与竞争。
// 轮转的单位是一个节点，不是整个清单或整个 fan-in；出队不等待配额。
type readyPool struct {
	wake  *sync.Cond
	turns list.List
	index map[*execution]*list.Element
}
type runQueue struct {
	x     *execution
	turns list.List
	index map[ZoneID]*list.Element
}
type zoneQueue struct {
	zone         ZoneID
	fast, normal []*dagNode
}

func (e *Engine) newPool() *readyPool {
	return &readyPool{wake: sync.NewCond(&e.mu), index: make(map[*execution]*list.Element)}
}
func (e *Engine) enqueueLocked(x *execution, n *dagNode) {
	p := e.zones[int(n.zone)%len(e.zones)]
	group := n.zone
	if n.dispatchTo != 0 {
		group = n.dispatchTo
	}
	if n.cpu || n.task != nil && n.task.Source.HP > 0 && n.task.Target.HP > 0 {
		p = e.compute
	}
	re := p.index[x]
	if re == nil {
		re = p.turns.PushBack(&runQueue{x: x, index: make(map[ZoneID]*list.Element)})
		p.index[x] = re
	}
	r := re.Value.(*runQueue)
	qe := r.index[group]
	if qe == nil {
		qe = r.turns.PushBack(&zoneQueue{zone: group})
		r.index[group] = qe
	}
	q := qe.Value.(*zoneQueue)
	if n.fast {
		q.fast = append(q.fast, n)
	} else {
		q.normal = append(q.normal, n)
	}
	p.wake.Signal()
}
func (p *readyPool) remove(x *execution) {
	if el := p.index[x]; el != nil {
		p.turns.Remove(el)
		delete(p.index, x)
	}
}
func popNode(q *[]*dagNode) *dagNode {
	v := *q
	n := v[0]
	v[0] = nil
	*q = v[1:]
	return n
}
func (p *readyPool) take() (*execution, *dagNode) {
	re := p.turns.Front()
	if re == nil {
		return nil, nil
	}
	p.turns.MoveToBack(re)
	r := re.Value.(*runQueue)
	qe := r.turns.Front()
	r.turns.MoveToBack(qe)
	q := qe.Value.(*zoneQueue)
	var n *dagNode
	if len(q.fast) > 0 {
		n = popNode(&q.fast)
	} else {
		n = popNode(&q.normal)
	}
	if len(q.normal)+len(q.fast) == 0 {
		r.turns.Remove(qe)
		delete(r.index, q.zone)
	}
	if r.turns.Len() == 0 {
		p.remove(r.x)
	}
	r.x.running++
	return r.x, n
}

func runNode(ctx context.Context, n *dagNode) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("worldtbs: worker panic: %v", v)
		}
	}()
	if err = ctx.Err(); err != nil {
		return err
	}
	return n.work(ctx)
}
func (e *Engine) worker(p *readyPool) {
	defer e.workers.Done()
	e.mu.Lock()
	defer e.mu.Unlock()
	for !e.closed {
		x, n := p.take()
		if n == nil {
			p.wake.Wait()
			continue
		}
		e.mu.Unlock()
		err := runNode(x.ctx, n)
		e.mu.Lock()
		x.running--
		if err != nil || x.failed != nil {
			if err == nil {
				err = x.failed
			}
			e.failLocked(x, err)
			continue
		}
		if n.collect {
			e.finishLocked(x, n.result)
			continue
		}
		for _, next := range n.next {
			next.wait--
			if next.wait == 0 {
				e.enqueueLocked(x, next)
			}
		}
	}
}
