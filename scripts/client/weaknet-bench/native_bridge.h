#include <dlfcn.h>
#include <stdlib.h>
#include "roost/client.h"

typedef struct bench_native_library {
  void *handle;
  __typeof__(&roost_abi_version) abi;
  __typeof__(&roost_default_options) defaults;
  __typeof__(&roost_create) create;
  __typeof__(&roost_connect) connect;
  __typeof__(&roost_connect_dual) connect_dual;
  __typeof__(&roost_request) request;
  __typeof__(&roost_poll) poll;
  __typeof__(&roost_cancel) cancel;
  __typeof__(&roost_active_link) active_link;
  __typeof__(&roost_destroy) destroy;
} bench_native_library;

static bench_native_library *bench_native_open(const char *path, const char **error) {
  bench_native_library *lib = calloc(1, sizeof(*lib));
  if (!lib) { *error = "native loader allocation failed"; return NULL; }
  lib->handle = dlopen(path, RTLD_NOW | RTLD_LOCAL);
  if (!lib->handle) { *error = dlerror(); free(lib); return NULL; }
#define BIND(field, symbol) do { \
  lib->field = (__typeof__(lib->field))dlsym(lib->handle, #symbol); \
  if (!lib->field) { *error = "missing native symbol " #symbol; dlclose(lib->handle); free(lib); return NULL; } \
} while (0)
  BIND(abi, roost_abi_version);
  BIND(defaults, roost_default_options);
  BIND(create, roost_create);
  BIND(connect, roost_connect);
  BIND(connect_dual, roost_connect_dual);
  BIND(request, roost_request);
  BIND(poll, roost_poll);
  BIND(cancel, roost_cancel);
  BIND(active_link, roost_active_link);
  BIND(destroy, roost_destroy);
#undef BIND
  return lib;
}
static void bench_native_close(bench_native_library *lib) { dlclose(lib->handle); free(lib); }
static uint32_t bench_native_abi(bench_native_library *lib) { return lib->abi(); }
static roost_options bench_native_defaults(bench_native_library *lib) { return lib->defaults(); }
static roost_client *bench_native_create(bench_native_library *lib, roost_options opts) { return lib->create(opts); }
static int bench_native_connect(bench_native_library *lib, roost_client *c, const char *host, uint16_t port, const uint8_t *ticket, size_t size, int hybrid, const char *key) {
  return hybrid ? lib->connect_dual(c, host, port, ticket, size, ROOST_DUAL_HYBRID, key) : lib->connect(c, host, port, ticket, size);
}
static uint32_t bench_native_request(bench_native_library *lib, roost_client *c, uint32_t id, uint32_t reply, const uint8_t *data, size_t size) { return lib->request(c, id, reply, data, size); }
static int bench_native_poll(bench_native_library *lib, roost_client *c, roost_event *event) { return lib->poll(c, event); }
static int bench_native_cancel(bench_native_library *lib, roost_client *c, uint32_t seq) { return lib->cancel(c, seq); }
static uint32_t bench_native_active(bench_native_library *lib, roost_client *c) { return lib->active_link(c); }
static void bench_native_destroy(bench_native_library *lib, roost_client *c) { lib->destroy(c); }
