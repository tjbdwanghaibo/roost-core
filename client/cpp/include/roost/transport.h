#ifndef ROOST_TRANSPORT_H
#define ROOST_TRANSPORT_H
#include "client.h"
#ifdef __cplusplus
extern "C" {
#endif
/* Raw reliable stream adapter for managed SDKs. No business auth or PB parsing.
 * Poll drives both links. All operations are serialized internally; destroy
 * must not overlap another call. Public key must be pinned out of band.
 * mode: 1=TCP, 2=UDP/KCP, 3=Hybrid (small writes use UDP, bulk uses TCP).
 * Hybrid keeps one Session with realtime/recovery lanes; UDP failure moves
 * both lanes to TCP without replacing the Session.
 * max_buffered_bytes: 16416..67108864 per direction, negotiated with Gate.
 * A failed create returns NULL. Established errors are available via error().
 */
typedef struct roost_transport roost_transport;
ROOST_API roost_transport *roost_transport_create(const char *numeric_address,
                                                  uint16_t port, uint32_t mode,
                                                  const char *public_key,
                                                  uint32_t max_buffered_bytes,
                                                  uint32_t connect_timeout_ms);
/* Optional QUIC backend. Mode TLS/TCP, UDP or Hybrid. server_name is the certificate
 * DNS name/IP, ca_pem NULL uses system trust (otherwise explicit PEM roots). */
ROOST_API roost_transport *roost_transport_create_quic(const char *numeric_address,
    uint16_t port, uint32_t mode, const char *server_name, const char *ca_pem,
    uint32_t max_buffered_bytes, uint32_t connect_timeout_ms);
/* Schedule a path probe on the current default route; 1=accepted. */
ROOST_API int roost_transport_network_changed(roost_transport *);
ROOST_API int roost_transport_migrate_quic(roost_transport *);
/* 0=connecting, 1=ready, -1=terminal. wait_ms is capped at 10.
 * Waits for network I/O, wake or the timeout; previously buffered unread bytes
 * alone do not interrupt it. Drain read separately whenever the consumer has
 * capacity, and call wake after freeing capacity or admitting a new write. */
ROOST_API int roost_transport_poll(roost_transport *, uint32_t wait_ms);
/* >=0 byte count (0 means backpressure/no data); -1 terminal.
 * write accepts all bytes or none; success is local admission, not peer ACK.
 * Reliable bytes remain cached until acknowledged; poll must keep running.
 * close returns without waiting for delivery. Previously admitted writes may
 * still reach the Gate; closing a transport does not roll back a request.
 * read leaves bytes in the session until taken; unread bytes hold the peer's
 * send window, so a caller that stops reading back-pressures the Gate.
 */
ROOST_API int roost_transport_write(roost_transport *, const uint8_t *, size_t);
ROOST_API int roost_transport_read(roost_transport *, uint8_t *, size_t);
/* Interrupts a poll that is waiting in select so newly written data is sent
 * without waiting for the poll timeout. Safe from any thread while the handle
 * is alive; it does not take the call lock. */
ROOST_API void roost_transport_wake(roost_transport *);
/* Primary link: Hybrid may carry bulk on TCP while this reports UDP. */
ROOST_API uint32_t roost_transport_active_link(roost_transport *);
ROOST_API size_t roost_transport_error(roost_transport *, char *, size_t);
ROOST_API void roost_transport_close(roost_transport *);
ROOST_API void roost_transport_destroy(roost_transport *);
#ifdef __cplusplus
}
#endif
#endif
