#pragma once
#include "stream_transport.hpp"

namespace roost::detail {
// TCP 与 KCP 模式共用 C ABI 的准入、读取与唤醒契约。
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
} // namespace roost::detail
