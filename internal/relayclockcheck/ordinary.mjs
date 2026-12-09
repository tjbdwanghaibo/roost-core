import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { createInterface } from 'node:readline';
import { once } from 'node:events';
import { setTimeout as sleep } from 'node:timers/promises';
const { RelayClient, LobbyClient } = await import(process.env.FC_SDK);
const proc = spawn(process.env.FC_TEST_SERVER, [], { stdio: ['pipe', 'pipe', 'inherit'] });
const end = once(proc, 'exit');
const lines = createInterface({ input: proc.stdout });
const clients = [];
const wait = async (desc, f, ms = 2500) => { let until = performance.now() + ms; while (!f()) {
    if (performance.now() >= until)
        throw Error(desc);
    await sleep(4);
} };
try {
    const { url } = JSON.parse((await once(lines, 'line'))[0]);
    const seat = (id, fast) => { const lobby = new LobbyClient(url, id); let socket; const client = new RelayClient(lobby, { game: 'fps', webSocket: u => (socket = new WebSocket(u)), framePolicy: fast ? 'fast' : undefined }); clients.push(client); const seen = { frames: [], inputs: [], keys: [], room: [], errors: [], begins: [], game: [], disconnects: [] }; client.onClockFrame(f => { seen.frames.push(f.frame); for (let i of f.inputs) {
        seen.inputs.push([f.frame, i.slot, i.seq, i.msg, [...i.body]]);
    } }); client.onClockBegin(b => seen.begins.push(b)); client.onClockCheckpoint(k => seen.keys.push([k.frame, [...k.body]])); client.onRoom(r => seen.room.push([r.msgId, [...r.payload]])); client.onGame(r => seen.game.push([r.msgId, [...r.payload]])); client.onDisconnected(d => seen.disconnects.push(d)); client.onRejected(e => seen.errors.push(e)); return { client, lobby, seen, cut: () => socket.close() }; };
    const [h, m, w, l] = [seat('a', true), seat('b', true), seat('w', true), seat('legacy', false)];
    const req = { game: 'fps', framePolicy: 'fast' };
    const lt = await l.lobby.createRoom({ game: 'fps', mode: 'old' });
    assert(lt.token.startsWith('rt1.'));
    await l.client.connect(lt);
    assert.equal(l.client.clockProgress, undefined);
    const ht = await h.lobby.createRoom({ ...req, mode: 'fast' });
    assert(ht.token.startsWith('rt3.') && ht.frameHz === 60);
    await h.client.connect(ht);
    await assert.rejects(() => m.lobby.joinRoom(ht.room.id, { game: 'fps' }));
    const mt = await m.lobby.joinRoom(ht.room.id, req);
    const mw = await m.client.connect(mt);
    await w.client.connect(await w.lobby.joinRoom(ht.room.id, req));
    await wait('three Begins', () => [h, m, w].every(s => s.seen.begins.length));
    assert.equal(m.client.submitFrameInput(1001, Uint8Array.of(55, 66)), 1);
    assert(m.client.sendRoom(0, 1002, Uint8Array.of(17, 23)));
    assert(m.client.sendGame(0, 555, Uint8Array.of(71)));
    await wait('author echo of sealed input, latest peer-only, game to host', () => [h, m, w].every(s => s.seen.inputs.length) && [h, w].every(s => s.seen.room.length) && h.seen.game.length);
    assert.equal(m.seen.room.length, 0);
    for (let s of [h, m, w])
        assert.deepEqual(s.seen.inputs[0], [h.seen.inputs[0][0], mw.slot, 1, 1001, [55, 66]]);
    for (let s of [h, w])
        assert.deepEqual(s.seen.room[0], [1002, [17, 23]]);
    assert.deepEqual(h.seen.game[0], [555, [71]]);
    let k = h.client.clockProgress.receivedThrough, term = h.client.clockProgress.timeline;
    assert(h.client.publishClockCheckpoint(term, k, Uint8Array.of(123, 101)));
    await wait('opaque checkpoints on all three', () => [h, m, w].every(s => s.seen.keys.length));
    for (let s of [h, m, w])
        assert.deepEqual(s.seen.keys[0], [k, [123, 101]]);
    const beginCount = w.seen.begins.length;
    w.cut();
    await wait('socket shutdown observed', () => w.seen.disconnects.length);
    await w.client.rejoin();
    await wait('rejoin uses key plus ring', () => w.seen.begins.length > beginCount && w.seen.keys.length >= 2 && w.client.clockProgress?.receivedThrough > k);
    await wait('30 more cuts', () => h.seen.frames.at(-1) >= k + 30n);
    for (let s of [h, m])
        for (let i = 1; i < s.seen.frames.length; i++)
            assert.equal(s.seen.frames[i], s.seen.frames[i - 1] + 1n);
    assert(!l.seen.frames.length && !l.seen.keys.length);
    assert.equal(l.seen.disconnects.length, 0);
    console.log(JSON.stringify({ ok: true, profile: 'ordinary-60', legacy: 'rt1', capability: 'rt3', hostFrames: h.seen.frames.length, memberFrames: m.seen.frames.length, watcherBegins: w.seen.begins.length, inputCut: Number(h.seen.inputs[0][0]), checkpointFrame: Number(k), sameInputOnThree: true, absoluteNoAuthorEcho: true, hostGamePreserved: true, keyReplayOnRejoin: true }));
}
finally {
    for (let c of clients.reverse())
        c.close();
    proc.stdin.end('\n');
    const [code] = await end;
    if (code !== 0)
        throw new Error('server exit ' + code);
}
