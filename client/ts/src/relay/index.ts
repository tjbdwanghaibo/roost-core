// @roost/client/relay：开房间场景（房主的客户端就是 host）——lobby 的 HTTP 调用（LobbyClient）与 relay 的 WebSocket 连接
// （RelayClient）；契约见 docs/networking/lobby.md、docs/networking/relay.md，帧格式与 Go 的 client/wire 相同（client/spec/relay-packets.json）。
export * from "./codec.js";
export * from "./lobby.js";
export { FrameTicketError, type FrameIdentity, type FrameHz } from "./frame-policy.js";
export type { ClockCursor, ClockBegin, ClockFrame, ClockCheckpoint, ClockInput, ClockProgress } from "./frame-clock.js";
export * from "./delivery-outbox.js";
export { DeliveryKind, encodeDelivery, decodeDelivery } from "./delivery-codec.js";
export { DELIVERY_CHUNK_HEADER, DELIVERY_BASELINE_MAX, DeliveryChunkReader, encodeDeliveryChunks } from "./delivery-chunks.js";
export type { DeliveryMessage, DeliveryMeta } from "./delivery-codec.js";
export { DELIVERY_AUTHORITY_STREAM, DELIVERY_MAX_SLOTS, DELIVERY_MAX_TEXT, DELIVERY_MAX_TTL, deliveryAdmissible } from "./delivery-admission.js";
export { DeliveryBacklogError } from "./delivery.js";
export type { DeliveryAudience, DeliveryHandler, DeliveryOptions, DeliverySeat, EventRequest, RelayDelivery, StateRequest } from "./delivery.js";
export * from "./compress.js";
export { DeliveryTicketError, RelayClient, RelayClosedError, RelayClientClosedError, SnapshotTooSoonError } from "./client.js";
export type {
  Disconnect,
  HostChange,
  HostRole,
  HostTakeover,
  LeaveResult,
  ReconnectPolicy,
  RelayClientOptions,
  RelayConnectTicket,
  SentSnapshot,
  SnapshotOptions,
  WebSocketLike,
} from "./client.js";
