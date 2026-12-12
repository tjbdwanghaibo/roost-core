import {Player} from './player.mjs';

const el = id => document.getElementById(id);
const p = new Player();
const storageKey = id => 'reportplayer.v1:' + id;
let online = true, playing = false, busy = false, error = '';

function render() {
  el('play').textContent = playing ? '暂停' : '播放';
  el('connect').textContent = online ? '模拟断线' : '重连';
  el('status').textContent = [online ? '已连接' : '已断线', `逻辑步 ${p.step}`,
    `连续收到 ${p.received} / 已应用 ${p.applied}`, p.result && '战果 ' + p.result, error].filter(Boolean).join(' · ');
  el('units').replaceChildren();
  for (const u of p.units.values()) {
    const tr = document.createElement('tr');
    for (const v of [u.ID, u.Pos, u.HP+'/'+u.MaxHP, u.Mana, u.Shield, u.Poison]) {
      const td = document.createElement('td'); td.textContent = v; tr.append(td);
    }
    el('units').append(tr);
  }
  el('events').replaceChildren();
  for (const e of p.last) {
    const li = document.createElement('li');
    const labels = {attack:'普攻',burst:'爆发',heal:'治疗',guard:'防护',poison:'中毒',wave:'下一波',clash:'双方同时交战',settle:'本场结算',retreat:'撤退'};
    const actors = [e.Actor && `施放者 ${e.Actor}`, e.Target && `目标 ${e.Target}`].filter(Boolean);
    const change = (e.Updates || []).map(u => `单位 ${u.ID} 剩 ${u.HP} 血`).join('，');
    li.textContent = [labels[e.Kind] || e.Kind, ...actors, change].filter(Boolean).join(' · ');
    el('events').append(li);
  }
}

async function req(id, op, cursor) {
  const res = await fetch('/api/report?' + new URLSearchParams({id, op, cursor}));
  if (!res.ok) throw Error('请求失败：' + res.status);
  return res.json();
}
function guarded(fn) {
  return async () => { try { await fn(); } catch (e) { error = e.message; playing = false; render(); } };
}
function saved(id) {
  try { return JSON.parse(sessionStorage.getItem(storageKey(id)) || 'null'); } catch { return null; }
}
function remember() {
  // Playback still works if the browser disallows local persistence.
  try { sessionStorage.setItem(storageKey(p.id), JSON.stringify([p.rev, p.applied])); } catch { /* no cursor retained */ }
}

async function select(id, resume) {
  const gen = p.select(id); playing = false; busy = true; online = true; error = ''; render();
  try {
    const bookmark = resume ? saved(id) : null;
    let cp = await req(id, 'checkpoint', 0), target = 0;
    if (bookmark && bookmark[0] === cp.Revision && Number.isSafeInteger(bookmark[1]) && bookmark[1] > 0) {
      target = bookmark[1]; cp = await req(id, 'checkpoint', target);
    }
    if (!p.install(gen, cp)) return;
    while (p.applied < target && gen === p.gen) {
      const from = p.received;
      if (!p.accept(gen, await req(id, 'page', from))) return;
      while (p.applied < target && p.next()) { /* rebuild at whole-step boundaries */ }
      if (p.applied < target && p.received === from) throw Error('游标超出可用战报');
    }
    if (gen === p.gen) remember();
  } catch (e) { if(gen === p.gen) throw e; }
  finally { if (p.gen === gen) { busy = false; render(); } }
}

async function next() {
  if (!online || busy || p.result || !p.rev) return;
  const gen = p.gen, id = p.id; busy = true;
  try {
    while (!p.next()) {
      const from = p.received;
      if (!p.accept(gen, await req(id, 'page', from))) return;
      if (p.received === from) break;
    }
    if (gen === p.gen) { remember(); if (p.result) playing = false; }
  } catch (e) { if (gen === p.gen) throw e; }
  finally { if (gen === p.gen) { busy = false; render(); } }
}

el('reports').onchange = guarded(() => select(el('reports').value, true));
el('restart').onclick = guarded(() => select(p.id, false));
el('next').onclick = guarded(next);
el('play').onclick = guarded(async () => {
  if (!online || p.result || !p.rev) return;
  playing = !playing; render(); if (playing) await next();
});
el('connect').onclick = guarded(async () => {
  if (online) { p.disconnect(); online = playing = busy = false; render(); }
  else { await select(p.id, true); }
});
setInterval(guarded(async () => { if (playing) await next(); }), 450);
await guarded(async () => {
  const r = await fetch('/api/list'); if (!r.ok) throw Error('战报列表不可用');
  for (const id of await r.json()) {
    const o = document.createElement('option'); o.value = o.textContent = id; el('reports').append(o);
  }
  if (el('reports').value) await select(el('reports').value, true);
})();
