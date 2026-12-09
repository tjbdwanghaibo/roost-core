// Runnable after `npm run build`; uses the public SDK. Supply real lobby credentials and IDs from your server's policy.
import { ALL, LobbyClient, RelayClient } from "../dist/relay/index.js";

// Example gameplay ONLY: each accepted one-byte input adds its value to a uint32 counter.
// An FC1 checkpoint for this game is the counter as a big-endian uint32 at the END of K.
export async function openCounterRoom({lobbyUrl, gameToken, game, mode, roomId, framePolicy, inputId, latestId, eventId,
  webSocket, onLatest = () => {}, onEvent = () => {}, onRejected = () => {}}) {
  const lobby = new LobbyClient(lobbyUrl, gameToken);
  const client = new RelayClient(lobby, {game,framePolicy,webSocket,reconnect:{maxAttempts:3}});
  const cuts = new Map();
  let timeline, applied, counter;
  function apply(value, f) {
    for (const e of f.inputs) if (e.msg === inputId && e.body.length === 1) value = (value + e.body[0]) >>> 0;
    return value;
  }
  function forgetWorld() { applied = counter = undefined; }
  client.onClockBegin(b => {
    const alreadyHaveBase = b.timeline === timeline && applied === b.baseFrame;
    cuts.clear(); timeline = b.timeline;
    if (alreadyHaveBase) return;
    forgetWorld();
    // This particular game defines genesis = 0 for a fresh timeline. Never invent a world for a nonzero base.
    if (b.baseFrame === 0n) { applied = 0n; counter = 0; }
  });
  client.onClockFrame(f => {
    cuts.set(f.frame,f); cuts.delete(f.frame - 120n); // current relay replay window
    if (applied !== undefined && applied + 1n === f.frame) { counter = apply(counter,f); applied = f.frame; }
  });
  client.onClockCheckpoint(k => {
    if (k.body.length !== 4) { forgetWorld(); return; }
    let value = new DataView(k.body.buffer,k.body.byteOffset,4).getUint32(0);
    for (let n = k.frame + 1n; n <= k.receivedThrough; ++n) {
      const f = cuts.get(n);
      if (!f) { forgetWorld(); return; } // missing suffix: caller can request a fresh sync, but must not present this as current
      value = apply(value,f);
    }
    counter = value; applied = k.receivedThrough;
  });
  client.onRoom(f => { if (f.msgId === latestId) onLatest(f.slot,f.payload); });
  client.onGame(f => { if (f.msgId === eventId) onEvent(f.slot,f.payload); });
  client.onRejected(onRejected);
  const ticket = roomId ? await lobby.joinRoom(roomId,{game,framePolicy}) : await lobby.createRoom({game,mode,framePolicy});
  await client.connect(ticket);
  return {
    client, roomId:ticket.room.id,
    world: () => applied === undefined ? undefined : {timeline,frame:applied,counter},
    add: n => {
      if (!Number.isInteger(n) || n < 0 || n > 255) throw new RangeError("counter delta must fit one byte");
      return client.submitFrameInput(inputId,Uint8Array.of(n));
    },
    // Latest is a complete presentation state, not input. eventId is an ordinary business event outside both FC lists.
    sendLatest: body => client.sendRoom(ALL,latestId,body),
    sendEvent: (target,body) => client.sendGame(target,eventId,body),
    publish: () => {
      if (applied === undefined) return false;
      const body = new Uint8Array(4); new DataView(body.buffer).setUint32(0,counter);
      return client.publishClockCheckpoint(timeline,applied,body);
    },
    sync: () => applied === undefined ? client.requestClockSync() : client.requestClockSync(timeline,applied),
  };
}
