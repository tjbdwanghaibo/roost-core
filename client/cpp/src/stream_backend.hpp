#pragma once
#include "stream_transport.hpp"

namespace roost::detail {
// 两种传输共享 C ABI 的准入、读取与唤醒契约，业务帧和事件循环保持一致。
struct stream_backend {
  virtual ~stream_backend() = default;
  virtual void step(unsigned wait_ms, bool wake_on_unread) = 0;
  virtual bool connected() const = 0;
  virtual unsigned active_link() const = 0;
  virtual size_t read(uint8_t *, size_t) = 0;
  virtual size_t write(const uint8_t *, size_t) = 0;
  virtual bool can_migrate() const { return false; }
  virtual bool migrate() { return false; }
};
#ifdef ROOST_WITH_QUIC
std::unique_ptr<stream_backend> open_quic(const std::string &address,
                                          uint16_t port, unsigned mode,
                                          size_t limit, uint32_t timeout,
                                          const quic_tls &tls,
                                          transport_wakeup &wakeup);
#endif
} // namespace roost::detail
