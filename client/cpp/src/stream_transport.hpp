#pragma once
#include <cstddef>
#include <cstdint>
#include <memory>
#include <string>

namespace roost::detail {
// 多个业务线程可 notify，网络线程独占 consume。所有使用者退出后才析构；
// 生命周期覆盖多次重连，避免跨线程持有短命 transport/socket 的指针。
class transport_wakeup {
public:
  transport_wakeup();
  ~transport_wakeup();
  transport_wakeup(const transport_wakeup &) = delete;
  transport_wakeup &operator=(const transport_wakeup &) = delete;
  void notify() noexcept;
  void consume() noexcept;
  std::uintptr_t descriptor() const noexcept;
  void wait(unsigned wait_ms);

private:
  struct state;
  std::unique_ptr<state> impl;
};

// 网络线程拥有此对象。mode=0 是现有 TCP，1/2/3 是新会话的 TCP/UDP/Hybrid。
// mode=0 的 write 返回 socket 实际写入量；1/2/3
// 返回会话接纳量，确认前仍持有缓存。 非阻塞写暂不可用时返回
// 0；链路接管不改变上层身份。
struct quic_tls { std::string server_name, ca_pem; };
struct stream_backend;
class stream_transport {
public:
  stream_transport(const std::string &address, uint16_t port, unsigned mode,
                   const std::string &server_key, size_t max_buffer,
                   uint32_t connect_timeout,
                   transport_wakeup *wakeup = nullptr, const quic_tls *tls = nullptr);
  ~stream_transport();
  stream_transport(const stream_transport &) = delete;
  stream_transport &operator=(const stream_transport &) = delete;
  void step(unsigned wait_ms = 0);
  // 只推进网络，不因旧的未读字节立即返回。供有独立接收队列的适配器使用；
  // write/read/stop 仍通过 transport_wakeup 提前结束等待。
  void poll(unsigned wait_ms);
  bool connected() const;
  size_t write(const uint8_t *data, size_t size);
  size_t read(uint8_t *data, size_t size);
  unsigned active_link() const;
  bool migrate();
  bool can_migrate() const;
  static bool supports_quic() noexcept;

private:
  struct state;
  std::unique_ptr<stream_backend> impl;
};
} // namespace roost::detail
