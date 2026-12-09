// FC1 协商与 HTTP 无关；手工交给 connect 的票据也必须经过同样的校验。
import { RelayProtocolError } from "./framing.js";

export type FrameHz = 30 | 60;
export interface FrameIdentity { framePolicy: string; frameHz: FrameHz; frameDigest: string }

export class FrameTicketError extends RelayProtocolError {
  constructor(message: string) { super(`FC1: ${message}`); this.name = "FrameTicketError"; }
}

export function checkFrameRequest(policy: string | undefined, delivery: unknown): void {
  if (policy === undefined) return;
  if (typeof policy !== "string" || !/^[a-z0-9_-]{1,64}$/.test(policy)) throw new FrameTicketError("invalid frame policy name");
  if (delivery !== undefined && delivery !== "session") throw new FrameTicketError("frame clock requires an ordinary room or an explicit DL1 session; recoverable+FC1 is not enabled");
}

export function checkFrameTicket(requested: string | undefined, t: Partial<FrameIdentity> & {token?: string}, room: Partial<FrameIdentity>): FrameIdentity | undefined {
  if (requested === undefined && [t, room].every(v => v.framePolicy === undefined && v.frameHz === undefined && v.frameDigest === undefined)) {
    if (typeof t.token === "string" && t.token.startsWith("rt3.")) throw new FrameTicketError("rt3 without an explicit frame policy");
    return undefined;
  }
  const {framePolicy, frameHz, frameDigest} = t;
  if (!requested || framePolicy !== requested || (frameHz !== 30 && frameHz !== 60) || typeof frameDigest !== "string" ||
      !/^[a-f0-9]{64}$/.test(frameDigest) || typeof t.token !== "string" || t.token.length > 1024 || !/^rt3\.[\x21-\x7e]+$/.test(t.token) ||
      (room.framePolicy !== undefined && room.framePolicy !== framePolicy) || (room.frameHz !== undefined && room.frameHz !== frameHz) ||
      (room.frameDigest !== undefined && room.frameDigest !== frameDigest)) throw new FrameTicketError("ticket does not match the requested frame policy, cadence, digest or token version");
  return {framePolicy, frameHz, frameDigest};
}
