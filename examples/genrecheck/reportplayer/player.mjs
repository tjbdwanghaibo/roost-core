// Headless and browser-compatible replay state. No RNG, target selection or reward calls.
export class Player {
  constructor() { this.gen = 0; this.select(''); }

  select(id) {
    this.gen++;
    this.id = id; this.rev = ''; this.units = new Map();
    this.pending = new Map(); this.ends = new Set(); this.last = [];
    this.received = this.applied = this.step = 0;
    this.finalAt = -1; this.result = this.pendingResult = '';
    return this.gen;
  }
  disconnect() { return ++this.gen; }

  install(gen, cp) {
    if (gen !== this.gen || cp.ID !== this.id) return false;
    this.rev = cp.Revision;
    this.units = new Map(cp.Units.map(u => [u.ID, {...u}]));
    this.pending.clear(); this.ends.clear(); this.last = [];
    this.received = this.applied = cp.BaseSeq;
    this.step = cp.Step; this.result = this.pendingResult = cp.Result || '';
    this.finalAt = cp.Result ? cp.BaseSeq : -1;
    return true;
  }

  accept(gen, page) {
    if (gen !== this.gen || this.id !== page.ID || !this.rev || this.rev !== page.Revision) return false;
    const end = page.After + page.Events.length;
    if (!Number.isSafeInteger(page.After) || page.After < 0 || !Number.isSafeInteger(end) || end > 65536)
      throw Error('事件范围无效');
    for (let i = 0; i < page.Events.length; i++) {
      const seq = page.After + i + 1;
      if (seq <= this.applied) continue;
      const ev = page.Events[i], old = this.pending.get(seq);
      if (old && JSON.stringify(old) !== JSON.stringify(ev)) throw Error('相同事件号的内容冲突，需要重新读取检查点');
      this.pending.set(seq, ev);
    }
    if (page.StepEnd && end > this.applied) this.ends.add(end);
    if (page.Result) {
      this.finalAt = end; this.pendingResult = page.Result;
      if (end === this.applied) this.result = page.Result;
    }
    while (this.pending.has(this.received + 1)) this.received++;
    return true;
  }

  next() {
    const first = this.applied + 1;
    if (first > this.received) return false;
    const step = this.pending.get(first).Step;
    let end = first;
    while (end < this.received && this.pending.get(end + 1).Step === step) end++;
    // A different following step or an explicit step boundary certifies the batch.
    if (end === this.received && !this.ends.has(end)) return false;
    const events = [];
    for (let n = first; n <= end; n++) {
      const ev = this.pending.get(n); events.push(ev);
      for (const u of ev.Updates || []) this.units.set(u.ID, {...u});
      this.pending.delete(n); this.ends.delete(n);
    }
    this.step = step; this.last = events; this.applied = end;
    if (end === this.finalAt) this.result = this.pendingResult;
    return true;
  }
}
