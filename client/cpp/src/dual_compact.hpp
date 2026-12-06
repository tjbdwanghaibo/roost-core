#pragma once
#include <algorithm>
#include <chrono>
#include <cstddef>
#include <cstdint>
#include <cstring>
#include <stdexcept>
#include <vector>

namespace roost::detail::dual_wire {
using bytes = std::vector<uint8_t>;

inline unsigned kcp_quiet_guard(int srtt, int variation, unsigned failover_ms) {
  if (srtt <= 0) return std::min(250u, failover_ms);
  const int64_t estimate = 3LL * srtt + 4LL * variation + 20;
  return unsigned(std::min<int64_t>(failover_ms, std::max<int64_t>(200, estimate)));
}

// 与 Go standbyProgressSince 一致：停滞后半段内收到过有效 TCP 记录才可接管。
// UDP 静默和业务 ACK 停滞分别传入自己的起点，不能混用两个计时器。
inline constexpr bool standby_progress_since(std::chrono::steady_clock::time_point last_tcp,
                                             std::chrono::steady_clock::time_point stalled_at,
                                             unsigned failover_ms) {
  using duration = std::chrono::steady_clock::duration;
  return last_tcp >= stalled_at + duration(std::chrono::milliseconds(failover_ms)) / 2;
}

// 单独用 lane 1 的 TCP Pong 验证本次静默。旧探测的迟到回包不能为下一次静默作证。
struct standby_witness {
  using time_point = std::chrono::steady_clock::time_point;
  time_point sent{}, proven{};
  bool confirmed(time_point last_udp) const { return proven != time_point{} && proven >= last_udp; }
  bool may_probe(time_point last_udp) const { return sent == time_point{} && !confirmed(last_udp); }
  void pong() {
    if (sent != time_point{}) {
      proven = sent;
      sent = {};
    }
  }
};

// 每个 lane 单独确认。KCP 只接收了 DATA 但拥塞窗口还未允许发送时，独立 ACK 仍按期发送。
struct delivery_ack {
  using clock = std::chrono::steady_clock;
  uint64_t frontier = 0;
  clock::time_point due{};
  bool on_queued_data = false;

  void path_ready(uint64_t received, clock::time_point now) {
    frontier = received;
    due = now;
    on_queued_data = false;
  }

  bool ready(uint64_t received, clock::time_point now, unsigned failover_ms, bool delay) {
    if (!delay || received - frontier >= 4)
      return true;
    if (due == clock::time_point{})
      due = now + std::chrono::milliseconds(std::min(20u, failover_ms / 8));
    return now >= due;
  }

  bool piggyback_transmitted(unsigned kcp_unsent) {
    const bool sent = on_queued_data && kcp_unsent == 0;
    on_queued_data = false;
    return sent;
  }

  void sent(uint64_t received) {
    frontier = received;
    due = {};
  }
};

struct message {
  uint8_t kind = 0;
  uint32_t epoch = 1;
  uint64_t seq = 0, ack = 0;
  bytes data;
  uint8_t lane = 0;
  bool more = false;
  uint32_t held = 0; // 此 lane 已确认但尚未消费的块数。
};

inline void append_uint(bytes &out, uint64_t n) {
  while (n >= 128) {
    out.push_back(uint8_t(n) | 0x80);
    n >>= 7;
  }
  out.push_back(uint8_t(n));
}

// 每个整数只有一种线格式。第十字节最多一位，重复的高位零组也无效。
inline bool read_uint(const uint8_t *&next, const uint8_t *end, uint64_t &n) {
  n = 0;
  for (unsigned shift = 0; shift < 64 && next != end; shift += 7) {
    const auto b = *next++;
    if (shift == 63 && b > 1)
      return false;
    n |= uint64_t(b & 0x7f) << shift;
    if (b < 128)
      return shift == 0 || b != 0;
  }
  return false;
}

inline bytes encode_message(const message &m) {
  bytes b;
  b.reserve(1 + 30 + m.data.size());
  b.push_back(uint8_t(m.kind | (m.lane << 3) | ((m.epoch - 1) << 4) |
                      (uint8_t(m.more) << 5)));
  if (m.kind == 1)
    append_uint(b, m.seq);
  append_uint(b, m.ack);
  append_uint(b, m.held);
  b.insert(b.end(), m.data.begin(), m.data.end());
  return b;
}

inline message decode_message(const bytes &b) {
  if (b.size() < 3 || b.size() > 31 + 16384)
    throw std::runtime_error("invalid compact dual message size");
  const auto f = b.front();
  message m;
  m.kind = f & 7;
  m.lane = (f >> 3) & 1;
  m.epoch = 1 + ((f >> 4) & 1);
  m.more = (f & 0x20) != 0;
  const auto *next = b.data() + 1, *end = b.data() + b.size();
  uint64_t held;
  if ((f & 0xc0) || m.kind == 0 || m.kind > 6 ||
      (m.kind == 1 && (!read_uint(next, end, m.seq) || !m.seq)) ||
      !read_uint(next, end, m.ack) || !read_uint(next, end, held) ||
      held > m.ack || held > 4096)
    throw std::runtime_error("invalid compact dual message fields");
  m.held = uint32_t(held);
  if (m.kind == 1) {
    if (next == end || end - next > 16384)
      throw std::runtime_error("invalid compact dual DATA payload");
    m.data.assign(next, end);
  } else if (next != end || m.more) {
    throw std::runtime_error("invalid compact dual control");
  }
  return m;
}

// TCP 已绑定唯一 Session；UDP 需要保留完整的 16 字节路由 ID。
inline void append_header(bytes &h, unsigned link, uint8_t flags,
                          const bytes &id, uint64_t seq) {
  h.insert(h.end(), {'R', 'D', '0', '5', uint8_t(link), flags});
  if (link == 2)
    h.insert(h.end(), id.begin(), id.end());
  append_uint(h, seq);
}

// 只解析协商后的 RD05 格式。完整的可变长头必须作为 AEAD 的关联数据。
inline size_t read_header(unsigned link, const uint8_t *p, size_t size,
                          const bytes &id, uint64_t &seq) {
  const size_t start = link == 2 ? 22 : 6;
  if (size < start + 1 + 16 || std::memcmp(p, "RD05", 4) || p[4] != link ||
      (link == 2 && std::memcmp(p + 6, id.data(), 16)))
    return 0;
  const uint8_t *next = p + start;
  if (!read_uint(next, p + size - 16, seq) || seq == 0)
    return 0;
  return size_t(next - p);
}
} // namespace roost::detail::dual_wire
