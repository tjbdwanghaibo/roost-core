#include "roost/transport.h"
#include "stream_transport.hpp"
#include <algorithm>
#include <cstring>
#include <memory>
#include <mutex>
#include <string>

struct roost_transport {
  std::mutex mutex;
  // 先于 stream 构造、后于它析构；wake 不取 mutex，可打断正在 select 的 poll。
  roost::detail::transport_wakeup wakeup;
  std::unique_ptr<roost::detail::stream_transport> stream;
  std::string error;
  bool quic = false;
  template <class F> int call(F action) {
    std::lock_guard<std::mutex> lock(mutex);
    if (!stream)
      return -1;
    try {
      return action(*stream);
    } catch (const std::exception &e) {
      error = e.what();
    } catch (...) {
      error = "native transport failed";
    }
    stream.reset();
    return -1;
  }
};
extern "C" {
roost_transport *roost_transport_create(const char *address, uint16_t port,
                                        uint32_t mode, const char *key,
                                        uint32_t limit, uint32_t timeout) {
  if (!address || !port || !mode || mode > 3 || !key || !timeout)
    return nullptr;
  try {
    auto handle = std::make_unique<roost_transport>();
    handle->stream = std::make_unique<roost::detail::stream_transport>(
        address, port, mode, key, limit, timeout, &handle->wakeup);
    return handle.release();
  } catch (...) {
    return nullptr;
  }
}
roost_transport *roost_transport_create_quic(const char *address, uint16_t port,
    uint32_t mode, const char *server_name, const char *ca_pem,
    uint32_t limit, uint32_t timeout) {
  if (!address || !port || (mode < 1 || mode > 3) || !server_name ||
      !*server_name || !timeout || !roost::detail::stream_transport::supports_quic())
    return nullptr;
  try {
    auto handle = std::make_unique<roost_transport>();
    handle->quic = true;
    roost::detail::quic_tls tls{server_name, ca_pem ? ca_pem : ""};
    handle->stream = std::make_unique<roost::detail::stream_transport>(
        address, port, mode, "", limit, timeout, &handle->wakeup, &tls);
    return handle.release();
  } catch (...) {
    return nullptr;
  }
}
int roost_transport_network_changed(roost_transport *p) {
  return p && p->call([](auto &s) { return int(s.migrate()); }) == 1;
}
int roost_transport_migrate_quic(roost_transport *p) {
  return p && p->quic ? roost_transport_network_changed(p) : 0;
}
int roost_transport_poll(roost_transport *p, uint32_t wait) {
  return p ? p->call([wait](auto &s) {
    s.poll(wait);
    return s.connected() ? 1 : 0;
  })
           : -1;
}
int roost_transport_write(roost_transport *p, const uint8_t *data,
                          size_t size) {
  if (!p || (!data && size))
    return -1;
  return p->call([=](auto &s) { return int(s.write(data, size)); });
}
int roost_transport_read(roost_transport *p, uint8_t *data, size_t size) {
  if (!p || (!data && size))
    return -1;
  return p->call([=](auto &s) { return int(s.read(data, size)); });
}
void roost_transport_wake(roost_transport *p) {
  if (p)
    p->wakeup.notify();
}
uint32_t roost_transport_active_link(roost_transport *p) {
  if (!p)
    return 0;
  int value = p->call([](auto &s) { return int(s.active_link()); });
  return value < 0 ? 0 : uint32_t(value);
}
size_t roost_transport_error(roost_transport *p, char *out, size_t size) {
  if (!p || !out || !size)
    return 0;
  std::lock_guard<std::mutex> lock(p->mutex);
  size_t count = std::min(size - 1, p->error.size());
  std::memcpy(out, p->error.data(), count);
  out[count] = 0;
  return count;
}
void roost_transport_close(roost_transport *p) {
  if (!p)
    return;
  std::lock_guard<std::mutex> lock(p->mutex);
  p->stream.reset();
  if (p->error.empty())
    p->error = "transport closed";
}
void roost_transport_destroy(roost_transport *p) { delete p; }
}
