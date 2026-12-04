/* Ordinary ABI 2 consumer, linked to the actual client library. No Gate/dial. */
#include <roost/client.h>
#include <roost/transport.h>
#include <stddef.h>
#include <stdint.h>

_Static_assert(sizeof(roost_options) == 28 && offsetof(roost_options, heartbeat_timeout_ms) == 24,
               "ABI 2 options passed/returned by value");
_Static_assert(offsetof(roost_event, generation) == 16 && offsetof(roost_event, data) == 24,
               "ABI 2 event fields");
#if UINTPTR_MAX == UINT64_MAX
_Static_assert(offsetof(roost_event, size) == 32 && offsetof(roost_event, status) == 40 && sizeof(roost_event) == 48,
               "64-bit ABI 2 event layout");
#endif

int main(void) {
  roost_options opts = roost_default_options();
  roost_event event = {0};
  if (roost_abi_version() != 2 || !opts.max_payload || !opts.connect_timeout_ms) return 1;
  roost_client *client = roost_create(opts);
  if (!client) return 2;
  int polled = roost_poll(client, &event);
  roost_disconnect(client);
  roost_destroy(client);
  if (polled != 0) return 3;
  if (roost_transport_create(NULL, 0, ROOST_DUAL_HYBRID, NULL, 0, 0)) return 4;
  return 0;
}
