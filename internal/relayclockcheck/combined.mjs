import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { createInterface } from 'node:readline';
import { once } from 'node:events';
import { setTimeout as sleep } from 'node:timers/promises';
const { RelayClient, LobbyClient } = await import(process.env.FC_SDK);
const proc = spawn(process.env.FC_TEST_SERVER, ['combined'], { stdio: ['pipe', 'pipe', 'inherit'] });
const end = once(proc, 'exit'), lines = createInterface({ input: proc.stdout });
const clients = [];
const wait = async (desc, f) => { let until = performance.now() + 4200; while (!f()) {
    if (performance.now() >= until)
        throw Error(desc);
    await sleep(4);
} };
let release, finishRestore;
const delayed = new Promise(resolve => release = resolve), restoring = new Promise(resolve => finishRestore = resolve);
try {
    const { url } = JSON.parse((await once(lines, 'line'))[0]);
    const framePolicy = 'strict-fc';
    const seat = id => { let socket; const lobby = new LobbyClient(url, id); const seen = { receipts: [], events: [], states: [], keys: [], inputs: [], starts: [], errors: [], intents: [], restores: [], replayed: [], cuts: 0, disconnected: 0 }; const client = new RelayClient(lobby, { game: 'fps', framePolicy, webSocket: url => (socket = new WebSocket(url)), delivery: { policy: 'session', applyEvent: async (m) => { seen.starts.push(m); if (id === 'b' && m.meta.request === 'e-1')
                await delayed; seen.events.push(m); }, applyState: m => { seen.states.push(m); }, restoreCheckpoint: async (m) => { seen.restores.push(m); await restoring; }, replayHostEvent: m => { seen.replayed.push(m); }, onIntent: m => { seen.intents.push(m); }, onReceipt: m => { seen.receipts.push(m); }, onError: e => { seen.errors.push(e.message); } } }); client.onDisconnected(() => seen.disconnected++); client.onClockFrame(f => { seen.cuts++; seen.inputs.push(...f.inputs); }); client.onClockCheckpoint(k => seen.keys.push(k)); clients.push(client); return { client, lobby, seen, cut: () => socket.close() }; };
    const h = seat('a'), m = seat('b'), w = seat('w');
    const req = { game: 'fps', delivery: 'session', framePolicy };
    const t = await h.lobby.createRoom({ ...req, mode: 'strict' });
    assert(t.token.startsWith('rt3.') && t.delivery === 'session' && t.frameHz === 30);
    await h.client.connect(t);
    await assert.rejects(() => m.lobby.joinRoom(t.room.id, { game: 'fps', delivery: 'session' }));
    const mw = await m.client.connect(await m.lobby.joinRoom(t.room.id, req));
    await w.client.connect(await w.lobby.joinRoom(t.room.id, req));
    await wait('three FC begin', () => [h, m, w].every(s => s.client.clockProgress));
    const hdl = h.client.delivery, mdl = m.client.delivery;
    assert(hdl && mdl);
    assert(mdl.submitIntent('i-1', 2000, Uint8Array.of(11)));
    await wait('host intent', () => h.seen.intents.length);
    assert.deepEqual([...h.seen.intents[0].body], [11]);
    assert(hdl.commitEvent({ request: 'e-1', from: mw.slot, ref: 'i-1', msg: 2002, stream: 'round', target: mw.slot }, Uint8Array.of(99)));
    await wait('member began applying event', () => m.seen.starts.length);
    const cutStart = m.seen.cuts;
    assert.equal(m.client.submitFrameInput(1001, Uint8Array.of(23)), 1);
    const pr = h.client.clockProgress;
    assert(h.client.publishClockCheckpoint(pr.timeline, pr.receivedThrough, Uint8Array.of(42)));
    assert(hdl.publishLatest({ key: 'pose', target: mw.slot, stream: 'round', after: 1n, msg: 2001, version: 1n }, Uint8Array.of(20)));
    await wait('sealed input, calibration and continuing clock while event blocked', () => [h, m, w].every(s => s.seen.inputs.length && s.seen.keys.length) && m.seen.cuts > cutStart + 3);
    assert.equal(mdl.cursor('round'), 0n);
    assert.equal(m.seen.events.length, 0);
    assert.equal(m.seen.states.length, 0);
    release();
    await wait('DL1 event applied then gated latest and committed receipt', () => mdl.cursor('round') === 1n && m.seen.states.length && h.seen.receipts.some(r => r.meta.code === 'committed'));
    assert.deepEqual([...m.seen.states[0].body], [20]);
    assert(hdl.publishDelta({ key: 'pose', target: mw.slot, stream: 'round', after: 1n, msg: 2001, base: 1n, version: 2n }, Uint8Array.of(21)));
    await wait('DL1 delta after correct base', () => m.seen.states.length >= 2);
    assert.deepEqual([...m.seen.states[1].body], [21]);
    assert(hdl.checkpoint(1n, Uint8Array.of(111)));
    m.cut();
    await wait('actual member disconnected', () => m.seen.disconnected > 0);
    assert(hdl.commitEvent({ request: 'e-2', msg: 2002, stream: 'round', target: mw.slot }, Uint8Array.of(100)));
    const second = await m.client.rejoin();
    assert.equal(second.slot, mw.slot);
    await wait('strict offline tail plus independent frame rejoin', () => m.seen.events.length === 2 && m.client.delivery.cursor('round') === 2n && m.seen.keys.length >= 2);
    assert.deepEqual(m.seen.events.map(e => [...e.body]), [[99], [100]]);
    assert(!m.seen.errors.length, m.seen.errors.join(','));
    const prevTerm = w.client.clockProgress.timeline;
    assert(await h.client.transfer(mw.slot));
    await wait('candidate restoring strict checkpoint', () => m.seen.restores.length);
    assert.equal(m.client.isHost, false);
    assert(!m.client.delivery.ready(m.client.epoch, 2n));
    finishRestore();
    await wait('strict authority tail restored', () => m.client.delivery.recoveredCursor === 2n);
    assert.deepEqual([...m.seen.restores[0].body], [111]);
    assert.deepEqual(m.seen.replayed.map(r => [...r.body]), [[100]]);
    assert(m.client.delivery.ready(m.client.epoch, 2n));
    await wait('new timeline waiting for calibrated world', () => m.client.isHost && [h, m, w].every(s => s.client.clockProgress?.timeline !== prevTerm && s.client.clockProgress?.waitingForBaseline === true));
    const now = m.client.clockProgress;
    assert(m.client.publishClockCheckpoint(now.timeline, now.receivedThrough, Uint8Array.of(124)));
    await wait('new world released by new host Key', () => [h, m, w].every(s => s.seen.keys.at(-1)?.body[0] === 124 && !s.client.clockProgress?.waitingForBaseline));
    assert.equal(h.client.publishClockCheckpoint(prevTerm, 0n, Uint8Array.of(1)), false);
    assert.equal(m.client.delivery.cursor('round'), 2n);
    console.log(JSON.stringify({ ok: true, profile: 'session-fc30', gateOnApply: true, clockCuts: m.seen.cuts, heldEventFramesAtLeast: 4, appliedEvents: m.seen.events.length, latestThenDelta: m.seen.states.length, observerSawPrivateEvent: w.seen.events.length, memberRejoinedSameSlot: true, strictRestoreBeforeReady: true, authorityTailReplayed: 1, newTermCalibrated: true }));
    assert(!w.seen.events.length);
}
finally {
    release();
    finishRestore();
    for (let c of clients.reverse())
        c.close();
    proc.stdin.end('\n');
    const [code] = await end;
    if (code !== 0)
        throw new Error('server exit ' + code);
}
