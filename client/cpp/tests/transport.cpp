#include "../src/stream_transport.hpp"
#include "../src/dual_compact.hpp"
#include "../include/roost/transport.h"
#include "../third_party/kcp/ikcp.h"
#include "../third_party/monocypher/monocypher.h"
#include <algorithm>
#include <array>
#include <chrono>
#include <cstring>
#include <deque>
#include <iostream>
#include <limits>
#include <map>
#include <stdexcept>
#include <thread>
#include <vector>
#ifdef _WIN32
#include <winsock2.h>
#include <ws2tcpip.h>
using socket_type = SOCKET;
using address_size = int;
constexpr socket_type invalid_socket = INVALID_SOCKET;
static void close_socket(socket_type s) { closesocket(s); }
static void nonblocking(socket_type s) {
  u_long one = 1;
  if (ioctlsocket(s, FIONBIO, &one))
    throw std::runtime_error("nonblocking");
}
#else
#include <arpa/inet.h>
#include <fcntl.h>
#include <sys/socket.h>
#include <unistd.h>
using socket_type = int;
using address_size = socklen_t;
constexpr socket_type invalid_socket = -1;
static void close_socket(socket_type s) { ::close(s); }
static void nonblocking(socket_type s) {
  if (fcntl(s, F_SETFL, fcntl(s, F_GETFL) | O_NONBLOCK))
    throw std::runtime_error("nonblocking");
#ifdef SO_NOSIGPIPE
  int one = 1;
  setsockopt(s, SOL_SOCKET, SO_NOSIGPIPE, &one, sizeof(one));
#endif
}
#endif
namespace roost::detail {
thread_local const uint32_t *test_kcp_ms = nullptr;
}
namespace {
using bytes = std::vector<uint8_t>;
using clock_type = std::chrono::steady_clock;
void require(bool condition, const char *reason) {
  if (!condition)
    throw std::runtime_error(reason);
}
void test_delivery_ack() {
  using namespace std::chrono_literals;
  roost::detail::dual_wire::delivery_ack ack;
  const auto start = clock_type::now();
  require(!ack.ready(1, start, 750, true), "sparse KCP ACK must wait for DATA");
  ack.on_queued_data = true;
  require(!ack.piggyback_transmitted(1) && !ack.piggyback_transmitted(0),
          "a congested KCP send queue cannot suppress a Session ACK");
  require(!ack.ready(1, start+19ms, 750, true) && ack.ready(1, start+20ms, 750, true),
          "congested DATA delayed Session ACK past its deadline");
  ack.on_queued_data = true;
  require(ack.piggyback_transmitted(0), "flushed DATA didn't carry its lane ACK");
  ack.sent(1);
  require(!ack.ready(4, start, 750, true) && ack.ready(5, start, 750, true),
          "four newly received chunks must acknowledge immediately");
  require(ack.ready(2, start, 750, false), "legacy and primary TCP ACKs must be immediate");
  ack.path_ready(1, start);
  require(ack.ready(1, start, 750, true), "a new UDP path needs an immediate authenticated ACK");
  ack.sent(1);
  require(!ack.ready(2, start, 750, true), "only the first ACK after migration is immediate");
  roost::detail::dual_wire::delivery_ack bulk;
  require(!bulk.ready(1, start, 100, true) && !bulk.ready(1, start+11ms, 100, true) &&
          bulk.ready(1, start+12ms, 100, true), "a lane's fixed delay is capped by failover/8");
  require(!ack.ready(2, start+12ms, 750, true), "lanes shared their deadlines");
}
void test_standby_health() {
  using namespace std::chrono_literals;
  namespace wire = roost::detail::dual_wire;
  require(wire::kcp_quiet_guard(0, 0, 750) == 250 &&
          wire::kcp_quiet_guard(10, 2, 750) == 200 &&
          wire::kcp_quiet_guard(80, 20, 750) == 340 &&
          wire::kcp_quiet_guard(500, 300, 750) == 750 &&
          wire::kcp_quiet_guard(100, 50, 100) == 100, "adaptive silence guard bounds");
  constexpr clock_type::time_point stalled{};
  static_assert(!wire::standby_progress_since(stalled, stalled, 750));
  static_assert(!wire::standby_progress_since(stalled + 375ms, stalled, 751));
  static_assert(wire::standby_progress_since(stalled + 375500us, stalled, 751));
  static_assert(wire::standby_progress_since(stalled + 400ms, stalled, 750));
  wire::standby_witness probe;
  const auto start = clock_type::now();
  probe.pong();
  require(!probe.confirmed(start) && probe.may_probe(start), "unsolicited standby pong");
  probe.sent = start + 90ms;
  require(!probe.may_probe(start), "duplicate standby probe");
  const auto resumed = start + 100ms;
  probe.pong();
  require(!probe.confirmed(resumed) && probe.may_probe(resumed), "late pong reused after live UDP");
  probe.sent = resumed + 100ms;
  probe.pong();
  require(probe.confirmed(resumed) && !probe.may_probe(resumed), "fresh standby proof lost");
}
void test_compact_wire() {
  namespace codec = roost::detail::dual_wire;
  // 固定字节与 Go 的 RD05 测试共享；每个黄金值独立于本端编码器。
  const bytes id{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15};
  const bytes body{0x39, 0x80, 0x01, 0x80, 0x80, 0x01, 0x03, 0xab};
  auto msg = codec::decode_message(body);
  require(msg.kind == 1 && msg.lane == 1 && msg.epoch == 2 && msg.more &&
              msg.seq == 128 && msg.ack == 16384 && msg.held == 3 &&
              msg.data == bytes{0xab} && codec::encode_message(msg) == body,
          "compact DATA golden");
  require(codec::encode_message(codec::message{2, 1, 0, 0, {}}) ==
              bytes{2, 0, 0},
          "compact ACK golden");
  for (const auto &bad :
       std::vector<bytes>{{0x41, 1, 0, 0, 1},
                          {0x07, 0, 0},
                          {0x22, 0, 0},
                          {2, 0, 0, 1},
                          {1, 0, 0, 0, 1},
                          {1, 1, 0, 0},
                          {2, 0, 1},
                          {2, 0x80, 0, 0},
                          {1, 0x80, 0, 0, 0, 1},
                          {2, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff,
                           0xff, 0x02, 0}}) {
    bool refused = false;
    try {
      codec::decode_message(bad);
    } catch (const std::runtime_error &) {
      refused = true;
    }
    require(refused, "invalid compact body accepted");
  }
  for (unsigned link : {1u, 2u}) {
    bytes expected{'R', 'D', '0', '5', uint8_t(link), uint8_t(link - 1)};
    if (link == 2)
      expected.insert(expected.end(), id.begin(), id.end());
    expected.insert(expected.end(), {0x80, 1});
    bytes encoded;
    codec::append_header(encoded, link, uint8_t(link - 1), id, 128);
    require(encoded == expected, "compact header golden");
    const size_t header = expected.size();
    expected.resize(header + 16);
    uint64_t counter = 0;
    require(codec::read_header(link, expected.data(), expected.size(), id,
                               counter) == header &&
                counter == 128,
            "compact counter");
    expected[header - 1] = 0; // Noncanonical 0x80 0x00.
    require(!codec::read_header(link, expected.data(), expected.size(), id,
                                counter),
            "overlong counter");
    expected[header - 2] = 0;
    require(!codec::read_header(link, expected.data(), expected.size(), id,
                                counter),
            "zero counter");
    expected = encoded;
    expected.resize(header + 16);
    expected[3] = '4';
    require(!codec::read_header(link, expected.data(), expected.size(), id,
                                counter),
            "RD04 in compact session");
  }
  bytes largest;
  const auto max_counter = std::numeric_limits<uint64_t>::max();
  codec::append_header(largest, 2, 0, id, max_counter);
  const auto max_header = largest.size();
  largest.resize(max_header + 1152 + 16);
  uint64_t decoded = 0;
  require(largest.size() == 1200 && codec::read_header(2, largest.data(), largest.size(), id, decoded) == max_header &&
          decoded == max_counter, "full KCP datagram plus largest RD05 UDP header and tag must fit 1200");
}
uint32_t now_ms() {
  return uint32_t(std::chrono::duration_cast<std::chrono::milliseconds>(
                      clock_type::now().time_since_epoch())
                      .count());
}
uint32_t get32(const uint8_t *p) {
  return uint32_t(p[0]) << 24 | uint32_t(p[1]) << 16 | uint32_t(p[2]) << 8 |
         p[3];
}
uint64_t get64(const uint8_t *p) {
  return uint64_t(get32(p)) << 32 | get32(p + 4);
}
void put32(uint8_t *p, uint32_t value) {
  for (int i = 3; i >= 0; --i) {
    p[i] = uint8_t(value);
    value >>= 8;
  }
}
void put64(uint8_t *p, uint64_t value) {
  for (int i = 7; i >= 0; --i) {
    p[i] = uint8_t(value);
    value >>= 8;
  }
}
void append(bytes &out, const uint8_t *p, size_t n) {
  out.insert(out.end(), p, p + n);
}
void append(bytes &out, const bytes &other) {
  append(out, other.data(), other.size());
}
void append(bytes &out, const char *literal) {
  append(out, reinterpret_cast<const uint8_t *>(literal), std::strlen(literal));
}
bytes hash(const bytes &data, size_t n = 32, const bytes &key = {}) {
  bytes out(n);
  crypto_blake2b_keyed(out.data(), n, key.data(), key.size(), data.data(),
                       data.size());
  return out;
}
bytes derive(bytes key, const char *label, size_t n = 32) {
  append(key, label);
  return hash(key, n);
}

// 真正的 loopback peer：用公钥握手和认证后的 KCP/TCP 帧驱动客户端，
// 可单独阻止 Session ACK，同时继续 KCP ACK/Pong，复现交付停滞。
class peer {
public:
  socket_type listener = invalid_socket, tcp = invalid_socket,
              udp = invalid_socket;
  uint16_t port = 0;
  bool legacy = false, ready = false, acknowledge_udp = true,
       acknowledge_tcp = true, saw_tcp_data = false;
  bool respond_to_probe = true;
  bool respond_to_tcp_probe = true;
  bool drop_kcp_push = false;
  uint16_t timeout_units = 100;
  uint32_t failover_ms = 100;
  bytes received;
  // Clock test: capture decrypted client KCP output, without ACKing its test PUSH.
  struct kcp_record { uint32_t at; uint8_t lane; size_t wire_bytes; bytes plain; };
  std::vector<kcp_record> capture;
  bool compact = false;
  bytes last_direct_record;
  std::string public_key;
  uint64_t received_sequence = 0;
  uint64_t client_ack = 0;
  // 客户端最近通告的接收窗口；hold_reads 时本端模拟“已确认但应用一直没读”。
  uint32_t client_held = 0;
  bool hold_reads = false;
  std::vector<uint64_t> tcp_data_sequences, udp_data_sequences;
  unsigned udp_records = 0, udp_pongs = 0, tcp_pings = 0, tcp_pongs = 0;
  clock_type::time_point last_udp_packet{};

  explicit peer(bool plain = false) : legacy(plain) {
    secret.fill(7);
    crypto_x25519_public_key(public_bytes.data(), secret.data());
    constexpr char hex[] = "0123456789abcdef";
    for (uint8_t b : public_bytes) {
      public_key += hex[b >> 4];
      public_key += hex[b & 15];
    }
    listener = ::socket(AF_INET, SOCK_STREAM, 0);
    require(listener != invalid_socket, "listen socket");
    sockaddr_in address{};
    address.sin_family = AF_INET;
    address.sin_addr.s_addr = htonl(INADDR_LOOPBACK);
    require(::bind(listener, reinterpret_cast<sockaddr *>(&address),
                   sizeof(address)) == 0,
            "bind TCP");
    address_size length = sizeof(address);
    require(getsockname(listener, reinterpret_cast<sockaddr *>(&address),
                        &length) == 0,
            "local address");
    port = ntohs(address.sin_port);
    require(::listen(listener, 1) == 0, "listen");
    nonblocking(listener);
    udp = ::socket(AF_INET, SOCK_DGRAM, 0);
    require(udp != invalid_socket, "UDP socket");
    require(::bind(udp, reinterpret_cast<sockaddr *>(&address),
                   sizeof(address)) == 0,
            "bind UDP");
    nonblocking(udp);
  }
  ~peer() {
    if (kcp)
      ikcp_release(kcp);
    if (tcp != invalid_socket)
      close_socket(tcp);
    if (udp != invalid_socket)
      close_socket(udp);
    if (listener != invalid_socket)
      close_socket(listener);
  }
  // 只发 FIN：本端还没读的数据会让 close 变成 RST，那是异常断开而不是正常关闭。
  void finish_tcp() {
#ifdef _WIN32
    ::shutdown(tcp, SD_SEND);
#else
    ::shutdown(tcp, SHUT_WR);
#endif
  }
  void close_tcp() {
    close_socket(tcp);
    tcp = invalid_socket;
    tcp_closed = true;
  }
  void poll(size_t tcp_record_limit = std::numeric_limits<size_t>::max()) {
    if (tcp == invalid_socket && !tcp_closed) {
      tcp = ::accept(listener, nullptr, nullptr);
      if (tcp != invalid_socket)
        nonblocking(tcp);
    }
    if (tcp != invalid_socket) {
      std::array<uint8_t, 32768> data{};
      const int n = int(::recv(tcp, reinterpret_cast<char *>(data.data()),
                               int(data.size()), 0));
      if (n > 0)
        append(tcp_input, data.data(), size_t(n));
      if (legacy) {
        append(received, tcp_input);
        tcp_input.clear();
      } else {
        if (!ready && tcp_input.size() >= 128)
          handshake();
        size_t records = 0;
        while (ready && tcp_input.size() >= 4 && records < tcp_record_limit) {
          const size_t size = get32(tcp_input.data());
          require(size <= 16500, "peer TCP length");
          if (tcp_input.size() < size + 4)
            break;
          auto plain = unseal(1, tcp_input.data() + 4, size);
          if (!roost::detail::test_kcp_ms) consume(plain, 1);
          tcp_input.erase(tcp_input.begin(), tcp_input.begin() + size + 4);
          ++records;
        }
      }
    }
    if (ready) {
      for (unsigned i = 0; i < 128; ++i) {
        std::array<uint8_t, 2048> data{};
        address_size length = sizeof(remote);
        const int n = int(::recvfrom(
            udp, reinterpret_cast<char *>(data.data()), int(data.size()), 0,
            reinterpret_cast<sockaddr *>(&remote), &length));
        if (n < 0)
          break;
        require(n <= 1200, "sealed UDP datagram exceeded the negotiated transport's MTU");
        ++udp_records;
        last_udp_packet = clock_type::now();
        remote_known = true;
        const auto plain = unseal(2, data.data(), size_t(n));
        if (auto time = roost::detail::test_kcp_ms) {
          if (data[5] == 1) {
            if ((plain.at(0) & 7) == 4) ++udp_pongs;
          } else {
            require(data[5] == 0 || data[5] == 2, "unexpected KCP lane");
            capture.push_back({*time, uint8_t(data[5] == 2), size_t(n), plain});
          }
          continue;
        }
        if (data[5] == 1) {
          require(plain.size() == 32 && plain[0] >= 2 && (plain[0] <= 4 || plain[0] == 6),
                  "peer direct control");
          consume(plain, 2);
          continue;
        }
        require(ikcp_input(kcp, reinterpret_cast<const char *>(plain.data()),
                           long(plain.size())) == 0,
                "peer KCP input");
        for (;;) {
          const int count = ikcp_peeksize(kcp);
          if (count < 0)
            break;
          bytes message(size_t(count), 0);
          require(ikcp_recv(kcp, reinterpret_cast<char *>(message.data()),
                            count) == count,
                  "peer KCP receive");
          consume(message, 2);
        }
      }
      ikcp_update(kcp, now_ms());
    }
    flush_tcp();
  }
  void send_message(unsigned link, uint8_t kind, uint32_t epoch,
                    uint64_t seq = 0, const bytes &payload = {},
                    uint64_t ack = 0, bool force_direct = false, uint8_t lane = 0, bool more = false,
                    uint32_t held = 0) {
    auto message = body(kind, epoch, seq, payload, ack, lane, more, held);
    if (link == 2) {
      if (force_direct || (kind >= 2 && kind <= 4)) {
        last_direct_record = seal(2, message, true);
        send_udp_record(last_direct_record);
        return;
      }
      require(ikcp_send(kcp, reinterpret_cast<const char *>(message.data()),
                        int(message.size())) >= 0,
              "peer KCP send");
    } else {
      auto record = seal(1, message);
      bytes frame(4);
      put32(frame.data(), uint32_t(record.size()));
      append(frame, record);
      output.push_back(std::move(frame));
    }
  }
  bytes body(uint8_t kind, uint32_t epoch, uint64_t seq, const bytes &payload,
             uint64_t ack, uint8_t lane, bool more, uint32_t held) {
    if (compact)
      return roost::detail::dual_wire::encode_message({kind, epoch, seq, ack, payload, lane, more, held});
    bytes message(32 + payload.size());
    message[0] = kind;
    message[1] = lane;
    message[2] = more ? 1 : 0;
    put32(message.data() + 4, epoch);
    put64(message.data() + 8, seq);
    put64(message.data() + 16, ack);
    put32(message.data() + 24, uint32_t(payload.size()));
    put32(message.data() + 28, held);
    std::copy(payload.begin(), payload.end(), message.begin() + 32);
    return message;
  }
  // A single authenticated in-order peer PUSH; UNA=0 deliberately leaves the
  // client's first PUSH unacknowledged so its ordinary RTO can be observed.
  void clock_push(uint8_t lane, uint32_t sn, uint8_t value) {
    auto data = body(1, 1, sn + 1, {value}, 0, lane, false, 0);
    bytes seg(24, 0);
    auto le = [&](size_t i, uint32_t n) {
      for (unsigned j = 0; j < 4; ++j) seg[i+j] = uint8_t(n >> (8*j));
    };
    le(0, kcp->conv ^ (uint32_t(lane) << 31));
    seg[4] = 81; seg[6] = 128;
    le(8, *roost::detail::test_kcp_ms); le(12, sn); le(20, uint32_t(data.size()));
    append(seg, data);
    send_udp_record(seal(2, seg, lane ? 2 : 0));
  }
  void send_udp_record(const bytes &record) {
    require(remote_known, "peer UDP address unknown");
    require(::sendto(udp, reinterpret_cast<const char *>(record.data()),
                     int(record.size()), 0,
                     reinterpret_cast<const sockaddr *>(&remote),
                     sizeof(remote)) == int(record.size()),
            "peer UDP send");
  }
  bytes authenticate_udp(const bytes &plain, uint8_t flags) {
    return seal(2, plain, flags);
  }
  unsigned kcp_pending() const { return kcp ? unsigned(ikcp_waitsnd(kcp)) : 0; }

private:
  std::array<uint8_t, 32> secret{}, public_bytes{};
  std::array<bytes, 2> send_keys, receive_keys;
  std::array<uint64_t, 2> counters{};
  bytes id, tcp_input;
  std::map<uint64_t, bytes> received_pending;
  std::deque<bytes> output;
  size_t output_offset = 0;
  sockaddr_in remote{};
  bool remote_known = false, tcp_closed = false;
  ikcpcb *kcp = nullptr;
  void handshake() {
    require(std::memcmp(tcp_input.data(), "RH04", 4) == 0, "peer hello magic");
    bytes shared(32);
    crypto_x25519(shared.data(), secret.data(), tcp_input.data() + 8);
    bytes material;
    append(material, "roost-dual-v4");
    append(material, shared);
    append(material, tcp_input.data() + 8, 32);
    append(material, public_bytes.data(), 32);
    append(material, tcp_input.data() + 40, 16);
    const auto master = hash(material);
    bytes hello(tcp_input.begin(), tcp_input.begin() + 128);
    const auto expected =
        hash(bytes(hello.begin(), hello.begin() + 96), 32, master);
    require(crypto_verify32(expected.data(), hello.data() + 96) == 0,
            "peer hello MAC");
    require(std::memcmp(hello.data() + 92, "RC01", 4) == 0, "compact capability not signed");
    // Existing loopback tests negotiate RD04. The scheduling test covers both.
    hello[4] = 4;
    hello[6] = uint8_t(timeout_units >> 8);
    hello[7] = uint8_t(timeout_units);
    std::fill(hello.begin() + 56, hello.begin() + 88, 9);
    put32(hello.data() + 92, failover_ms | (compact ? 0x80000000u : 0));
    const auto mac = hash(bytes(hello.begin(), hello.begin() + 96), 32, master);
    std::copy(mac.begin(), mac.end(), hello.begin() + 96);
    material = master;
    append(material, hello.data() + 56, 32);
    append(material, "session");
    const auto key = hash(material);
    id = derive(key, "id", 16);
    send_keys = {derive(key, "s2c-tcp"), derive(key, "s2c-udp")};
    receive_keys = {derive(key, "c2s-tcp"), derive(key, "c2s-udp")};
    const uint32_t conv = uint32_t(id[0]) | uint32_t(id[1]) << 8 |
                          uint32_t(id[2]) << 16 | uint32_t(id[3]) << 24;
    kcp = ikcp_create(conv, this);
    require(kcp != nullptr, "peer KCP create");
    ikcp_setmtu(kcp, 1152);
    ikcp_wndsize(kcp, 128, 128);
    ikcp_nodelay(kcp, 1, 10, 2, 0);
    ikcp_setoutput(kcp, [](const char *p, int n, ikcpcb *, void *user) {
      auto &self = *static_cast<peer *>(user);
      if (!self.remote_known)
        return 0;
      bytes plain(reinterpret_cast<const uint8_t *>(p),
                  reinterpret_cast<const uint8_t *>(p) + n);
      if (self.drop_kcp_push) {
        // 保留 KCP 自身 ACK，只阻断有序消息的数据段；控制确认不能
        // 因同方向的可靠数据缺口一直等在 KCP 队列后面。
        bytes acknowledgements;
        for (size_t offset = 0; offset + 24 <= plain.size();) {
          const auto *segment = plain.data() + offset;
          const size_t payload =
              size_t(segment[20]) | size_t(segment[21]) << 8 |
              size_t(segment[22]) << 16 | size_t(segment[23]) << 24;
          require(payload <= plain.size() - offset - 24,
                  "peer KCP segment length");
          if (segment[4] != 81)
            append(acknowledgements, segment, payload + 24);
          offset += payload + 24;
        }
        plain = std::move(acknowledgements);
        if (plain.empty())
          return 0;
      }
      const auto record = self.seal(2, plain);
      return int(::sendto(self.udp,
                          reinterpret_cast<const char *>(record.data()),
                          int(record.size()), 0,
                          reinterpret_cast<const sockaddr *>(&self.remote),
                          sizeof(self.remote)));
    });
    tcp_input.erase(tcp_input.begin(), tcp_input.begin() + 128);
    output.push_back(std::move(hello));
    ready = true;
  }
  bytes seal(unsigned link, const bytes &plain, uint8_t flags = 0) {
    bytes record;
    auto counter = ++counters[link - 1];
    if (compact) {
      roost::detail::dual_wire::append_header(record, link, flags, id, counter);
    } else {
      record.resize(32);
      std::memcpy(record.data(), "RD04", 4);
      record[4] = uint8_t(link);
      record[5] = flags;
      std::copy(id.begin(), id.end(), record.begin() + 8);
      put64(record.data() + 24, counter);
    }
    auto header = record.size();
    record.resize(header + plain.size() + 16);
    std::array<uint8_t, 24> nonce{};
    put64(nonce.data() + 16, counter);
    crypto_aead_lock(record.data() + header, record.data() + header + plain.size(),
                     send_keys[link - 1].data(), nonce.data(), record.data(),
                     header, plain.data(), plain.size());
    return record;
  }
  bytes unseal(unsigned link, const uint8_t *record, size_t size) {
    uint64_t counter = 0;
    size_t header = 32;
    if (compact) {
      header = roost::detail::dual_wire::read_header(link, record, size, id, counter);
      require(header != 0, "peer compact record");
    } else {
      require(size >= 48 && std::memcmp(record, "RD04", 4) == 0 && record[4] == link,
              "peer record");
      counter = get64(record + 24);
    }
    std::array<uint8_t, 24> nonce{};
    put64(nonce.data() + 16, counter);
    bytes plain(size - header - 16);
    require(crypto_aead_unlock(plain.data(), record + size - 16,
                               receive_keys[link - 1].data(), nonce.data(),
                               record, header, record + header, plain.size()) == 0,
            "peer record MAC");
    return plain;
  }
  void consume(const bytes &message, unsigned link) {
    require(message.size() >= 32, "peer message size");
    const auto epoch = get32(message.data() + 4);
    client_ack = std::max(client_ack, get64(message.data() + 16));
    client_held = get32(message.data() + 28);
    const uint32_t held = hold_reads ? uint32_t(received_sequence) : 0;
    if (message[0] == 1) {
      const auto sequence = get64(message.data() + 8);
      (link == 1 ? tcp_data_sequences : udp_data_sequences).push_back(sequence);
      saw_tcp_data = saw_tcp_data || link == 1;
      if ((link == 1 && !acknowledge_tcp) || (link == 2 && !acknowledge_udp))
        return;
      if (sequence > received_sequence) {
        bytes payload(message.begin() + 32, message.end());
        const auto inserted = received_pending.emplace(sequence, payload);
        require(inserted.second || inserted.first->second == payload,
                "peer conflicting duplicate");
        while (!received_pending.empty() &&
               received_pending.begin()->first == received_sequence + 1) {
          auto next = received_pending.begin();
          received_sequence = next->first;
          append(received, next->second);
          received_pending.erase(next);
        }
      }
      send_message(link, 2, epoch, 0, {}, received_sequence, false, 0, false,
                   hold_reads ? uint32_t(received_sequence) : 0);
    } else if (message[0] == 3) {
      if (link == 1)
        ++tcp_pings;
      if (respond_to_probe && (link != 1 || respond_to_tcp_probe))
        send_message(link, 4, epoch, 0, {}, received_sequence, false, message[1], false, held);
    } else if (message[0] == 4) {
      if (link == 1)
        ++tcp_pongs;
      else
        ++udp_pongs;
    }
  }
  void flush_tcp() {
    while (tcp != invalid_socket && !output.empty()) {
      const auto &next = output.front();
      int flags = 0;
#ifdef MSG_NOSIGNAL
      flags = MSG_NOSIGNAL;
#endif
      const int n = int(::send(
          tcp, reinterpret_cast<const char *>(next.data() + output_offset),
          int(next.size() - output_offset), flags));
      if (n <= 0)
        break;
      output_offset += size_t(n);
      if (output_offset == next.size()) {
        output.pop_front();
        output_offset = 0;
      }
    }
  }
};
void tick(peer &server, roost::detail::stream_transport &client) {
  server.poll();
  client.step(0);
  server.poll();
  std::this_thread::sleep_for(std::chrono::milliseconds(1));
}
template <class F>
void until(peer &server, roost::detail::stream_transport &client, F predicate) {
  const auto deadline = clock_type::now() + std::chrono::seconds(2);
  while (!predicate()) {
    require(clock_type::now() < deadline, "transport test deadline");
    tick(server, client);
  }
}
void drain(roost::detail::stream_transport &client, bytes &out) {
  std::array<uint8_t, 4096> buffer{};
  for (;;) {
    const auto count = client.read(buffer.data(), buffer.size());
    if (!count)
      return;
    append(out, buffer.data(), count);
  }
}
// The protocol clock is held while real loopback sockets drain. A direct
// ping/pong fences previously emitted records without creating KCP traffic.
void test_adapter_kcp_clock(bool compact) {
  uint32_t now = 1000;
  struct clock_scope {
    explicit clock_scope(const uint32_t &t) { roost::detail::test_kcp_ms = &t; }
    ~clock_scope() { roost::detail::test_kcp_ms = nullptr; }
  } scope(now);
  peer server;
  server.compact = compact;
  server.failover_ms = 5000;
  roost::detail::stream_transport client("127.0.0.1", server.port, 3, server.public_key, 1u << 20, 1000);
  until(server, client, [&] { return client.connected(); });
  auto fence = [&] {
    auto pongs = server.udp_pongs;
    server.send_message(2, 3, 1);
    until(server, client, [&] { return server.udp_pongs > pongs; });
  };
  auto send_pair = [&](uint32_t sn) {
    server.clock_push(0, sn, uint8_t(2*sn));
    server.clock_push(1, sn, uint8_t(2*sn+1));
    bytes received;
    until(server, client, [&] { drain(client, received); return received.size() >= 2; });
    std::sort(received.begin(), received.end());
    require(received == bytes({uint8_t(2*sn), uint8_t(2*sn+1)}), "both lane payloads must be delivered");
    fence();
  };
  const uint8_t local = 'Z';
  now = 1001; // Between normal updates. No peer PUSH or ACK has been sent.
  require(client.write(&local, 1) == 1, "new local DATA not admitted");
  until(server, client, [&] { return !server.capture.empty(); });
  auto first = server.capture.front();
  require(first.at == now && first.lane == 0 && first.plain.size() > 24 && first.plain[4] == 81 &&
          first.plain[12] == 0 && first.plain.back() == local, "new DATA did not emit its first PUSH this turn");
  now = 1010;
  send_pair(0); // Lazily initializes the bulk KCP. Do not score its first Update.
  now = 1020;
  client.poll(0);
  fence();
  server.capture.clear();
  const std::array<uint32_t, 3> arrivals{1021, 1024, 1027};
  for (uint32_t i = 0; i < arrivals.size(); ++i) { now = arrivals[i]; send_pair(i+1); }
  now = 1030;
  client.poll(0);
  fence();
  size_t early = 0, wire_bytes = 0;
  std::array<unsigned, 2> packets{};
  std::array<std::vector<uint32_t>, 2> sn_seen;
  std::array<std::vector<uint32_t>, 2> waits;
  for (const auto &r : server.capture) {
    require(!r.plain.empty() && r.plain.size()%24 == 0, "not an ACK-only datagram");
    ++packets[r.lane];
    wire_bytes += r.wire_bytes;
    early += r.at < 1030;
    for (size_t k = 0; k < r.plain.size(); k += 24) {
      auto le = [&](size_t off) { return uint32_t(r.plain[k+off]) | (uint32_t(r.plain[k+off+1]) << 8) |
        (uint32_t(r.plain[k+off+2]) << 16) | (uint32_t(r.plain[k+off+3]) << 24); };
      require(r.plain[k+4] == 82 && le(20) == 0, "expected only stock KCP ACK segments");
      auto sn = le(12);
      require(sn >= 1 && sn <= 3 && le(8) == arrivals[sn-1] && r.at >= arrivals[sn-1], "unexpected ACK identity or clock");
      sn_seen[r.lane].push_back(sn);
      waits[r.lane].push_back(r.at - arrivals[sn-1]);
    }
  }
  for (const auto &sns : sn_seen) require(sns == std::vector<uint32_t>({1,2,3}), "missing, duplicated or cross-lane ACK");
  // No peer ACK for local SN=0: no proactive copies, then exactly one RTO
  // retransmit on the first 10ms update after its initial 200ms timeout.
  server.capture.clear();
  for (now = 1040; now <= 1200; now += 10) client.poll(0);
  now = 1200; fence();
  require(server.capture.empty(), "retransmit before stock RTO");
  now = 1210; client.poll(0); fence();
  require(server.capture.size() == 1, "missing or duplicate RTO retransmit");
  const auto &retry = server.capture.front();
  require(retry.lane == first.lane && retry.plain.size() == first.plain.size() && retry.plain[4] == 81 &&
          std::equal(first.plain.begin()+12, first.plain.begin()+16, retry.plain.begin()+12) &&
          std::equal(first.plain.begin()+24, first.plain.end(), retry.plain.begin()+24), "RTO changed lane, SN or payload");
  std::cout << (compact ? "RD05" : "RD04") << " local_first_ms=" << first.at-1001
            << " ack_only_packets(rt,bulk)=" << packets[0] << ',' << packets[1]
            << " sealed_udp_payload_bytes=" << wire_bytes << " pre_tick_packets=" << early
            << " ack_wait_ms(rt/bulk)=";
  for (const auto &lane : waits) std::cout << '[' << lane[0] << ',' << lane[1] << ',' << lane[2] << ']';
  std::cout << " RTO_repeat_ms=" << retry.at-first.at << '\n';
  require(compact ? (early == 0 && packets[0] == 1 && packets[1] == 1) :
                    (early == 6 && packets[0] == 3 && packets[1] == 3),
          compact ? "RD05 receive-only turn flushed before the KCP deadline" : "RD04 receive behavior changed");
}
void expect_receive_error(peer &server, roost::detail::stream_transport &client,
                          const char *expected) {
  try {
    const auto deadline = clock_type::now() + std::chrono::milliseconds(100);
    while (clock_type::now() < deadline)
      tick(server, client);
  } catch (const std::runtime_error &error) {
    require(std::strcmp(error.what(), expected) == 0, error.what());
    return;
  }
  throw std::runtime_error(std::string("missing receive error: ") + expected);
}

bool wake_readable(roost::detail::transport_wakeup &wakeup, unsigned wait_ms) {
  const auto socket = socket_type(wakeup.descriptor());
  fd_set reads;
  FD_ZERO(&reads);
  FD_SET(socket, &reads);
  timeval wait{};
  wait.tv_sec = wait_ms / 1000;
  wait.tv_usec = (wait_ms % 1000) * 1000;
  const int count = select(int(socket) + 1, &reads, nullptr, nullptr, &wait);
  require(count >= 0, "wake select failed");
  return count != 0;
}

void test_wakeup_coalescing_and_handoff() {
  roost::detail::transport_wakeup wakeup;
  for (unsigned i = 0; i < 4096; ++i)
    wakeup.notify();
  require(wake_readable(wakeup, 0), "notification before wait was lost");
  wakeup.consume();
  require(!wake_readable(wakeup, 0), "wake notifications did not coalesce");

  // 每一轮消费完再投递，覆盖 consume 与下一次 select 之间的窗口；
  // 通知可能先于 select，也可能在其等待期间到达，均不得丢失。
  for (unsigned i = 0; i < 128; ++i) {
    std::thread producer([&] { wakeup.notify(); });
    const bool received = wake_readable(wakeup, 1000);
    producer.join();
    require(received, "cross-thread wake notification was lost");
    wakeup.consume();
    require(!wake_readable(wakeup, 0), "consumed wake stayed readable");
  }
  std::vector<std::thread> producers;
  for (unsigned i = 0; i < 4; ++i)
    producers.emplace_back([&] {
      for (unsigned n = 0; n < 1024; ++n)
        wakeup.notify();
    });
  for (auto &producer : producers)
    producer.join();
  require(wake_readable(wakeup, 0), "concurrent wake notifications were lost");
  wakeup.consume();
  require(!wake_readable(wakeup, 0),
          "concurrent wake left a notification flood");
}

void test_transport_consumes_wakeup() {
  peer server(true);
  roost::detail::transport_wakeup wakeup;
  roost::detail::stream_transport client("127.0.0.1", server.port, 0, "",
                                         1u << 20, 1000, &wakeup);
  until(server, client, [&] { return client.connected(); });
  wakeup.notify();
  client.step(10);
  require(!wake_readable(wakeup, 0), "transport did not consume select wake");
  const bytes payload(128, 42);
  require(client.write(payload.data(), payload.size()) == payload.size(),
          "wake disturbed socket ownership");
  until(server, client, [&] { return server.received == payload; });
}

void test_buffered_receive_does_not_wait_for_socket() {
  peer server;
  roost::detail::stream_transport client("127.0.0.1", server.port, 1,
                                         server.public_key, 1u << 20, 1000);
  until(server, client, [&] { return client.connected(); });
  const bytes payload(512, 73);
  server.send_message(1, 1, 1, 1, payload);
  // Session ACK 证明完整载荷已进入客户端 rx；此后停止 peer.poll，
  // 避免对端 Pong 或其他新包提前唤醒 select，掩盖已有数据上的等待。
  until(server, client, [&] { return server.client_ack == 1; });
  bytes result;
  result.reserve(payload.size());
  const auto start = clock_type::now();
  for (size_t i = 0; i < payload.size(); ++i) {
    client.step(10);
    uint8_t value = 0;
    require(client.read(&value, 1) == 1, "buffered byte became unavailable");
    result.push_back(value);
  }
  const auto elapsed = clock_type::now() - start;
  require(result == payload, "buffered receive changed stream bytes");
  // 512 次旧路径会累计约 5.12s 的 select 超时。2s 只排除这类
  // 重复等待，不要求单次调用达到微秒级；测量段没有 sleep 或线程竞速。
  std::cout
      << "buffered receive 512 steps: "
      << std::chrono::duration_cast<std::chrono::milliseconds>(elapsed).count()
      << "ms\n";
  require(elapsed < std::chrono::seconds(2),
          "buffered receive waited repeatedly for new socket data");
}

// 托管适配器可能已满，不能继续 read。raw poll 必须继续等网络/唤醒/定时器，
// 已交付给 read 队列的旧数据不能让 poll 忙转；对端正常关闭但尚有未读数据也一样。
void test_raw_poll_waits_with_unread_data(bool closed) {
  peer server;
  std::unique_ptr<roost_transport, decltype(&roost_transport_destroy)> client(
      roost_transport_create("127.0.0.1", server.port, 1, server.public_key.c_str(), 1u << 20, 1000),
      roost_transport_destroy);
  require(bool(client), "raw transport create");
  const auto deadline = clock_type::now() + std::chrono::seconds(2);
  auto poll = [&] {
    require(clock_type::now() < deadline, "raw transport setup deadline");
    server.poll();
    require(roost_transport_poll(client.get(), 0) >= 0, "raw transport setup poll");
    server.poll();
  };
  while (!server.ready) poll();
  const bytes payload(512, 73);
  server.send_message(1, 1, 1, 1, payload);
  while (server.client_ack != 1) poll();
  if (closed) server.finish_tcp();
  // 接收 ACK 证明 rx 中有完整消息。此后 peer 不主动发新消息，最多残留有限控制包。
  const auto start = clock_type::now();
  for (int i = 0; i < 20; ++i)
    require(roost_transport_poll(client.get(), 10) == 1, "unread bytes lost before read");
  const auto elapsed = clock_type::now() - start;
  require(elapsed >= std::chrono::milliseconds(100), "raw poll spun on unread bytes");
  bytes got(payload.size());
  require(roost_transport_read(client.get(), got.data(), got.size()) == int(got.size()) && got == payload,
          "raw poll discarded unread data");
  if (closed)
    require(roost_transport_poll(client.get(), 0) == -1, "raw close was not reported after draining");
}

void test_mixed_receive_order_and_takeover() {
  peer server;
  roost::detail::stream_transport client("127.0.0.1", server.port, 3,
                                         server.public_key, 1u << 20, 1000);
  until(server, client, [&] { return server.udp_records != 0; });
  server.send_message(1, 1, 1, 3, bytes{'c'});
  server.send_message(2, 1, 1, 2, bytes{'b'});
  server.send_message(2, 1, 1, 2, bytes{'b'});
  until(server, client, [&] { return server.kcp_pending() == 0; });
  bytes result;
  drain(client, result);
  require(result.empty() && server.client_ack == 0,
          "mixed receive exposed or acknowledged a non-contiguous prefix");
  server.send_message(1, 1, 1, 1, bytes{'a'});
  until(server, client, [&] {
    drain(client, result);
    return result == bytes{'a', 'b', 'c'};
  });
  until(server, client, [&] { return server.client_ack == 3; });

  // 旧 epoch 已认证但未连续的块跨接管保留；新 TCP 只补缺口便可交付。
  server.send_message(1, 1, 1, 5, bytes{'e'});
  server.send_message(1, 5, 2);
  until(server, client, [&] { return client.active_link() == 1; });
  server.send_message(1, 1, 2, 4, bytes{'d'});
  server.send_message(1, 1, 2, 5, bytes{'e'});
  until(server, client, [&] {
    drain(client, result);
    return result == bytes{'a', 'b', 'c', 'd', 'e'} && server.client_ack == 5;
  });
  tick(server, client);
  drain(client, result);
  require(result == bytes({'a', 'b', 'c', 'd', 'e'}),
          "takeover delivered a buffered chunk twice");
}

void test_bulk_lane_does_not_block_or_interleave_live() {
  peer server;
  roost::detail::stream_transport client("127.0.0.1", server.port, 3,
                                         server.public_key, 1u << 20, 1000);
  until(server, client, [&] { return server.udp_records != 0; });
  server.send_message(1, 1, 1, 1, bytes{'B'}, 0, false, 1, true);
  server.send_message(2, 1, 1, 1, bytes{'L'});
  bytes result;
  until(server, client, [&] { drain(client, result); return !result.empty(); });
  require(result == bytes{'L'}, "partial bulk blocked or polluted live message");
  // 接管保留大块的半消息；补齐后只交付一次完整消息，不能把新实时数据插在中间。
  server.send_message(1, 5, 2);
  until(server, client, [&] { return client.active_link() == 1; });
  server.send_message(1, 1, 2, 2, bytes{'E'}, 0, false, 1);
  server.send_message(1, 1, 2, 2, bytes{'E'}, 0, false, 1);
  server.send_message(1, 1, 2, 2, bytes{'N'});
  until(server, client, [&] { drain(client, result); return result.size() >= 4; });
  require(result == bytes({'L', 'B', 'E', 'N'}), "lane takeover corrupted message ordering");
}

void test_reorder_budget_and_duplicates() {
  peer server;
  roost::detail::stream_transport client("127.0.0.1", server.port, 3,
                                         server.public_key, 32768, 1000);
  until(server, client, [&] { return server.udp_records != 0; });
  const bytes second(16300, 2), first(16300, 1);
  server.send_message(1, 1, 1, 2, second);
  server.send_message(1, 1, 1, 2, second);
  server.send_message(2, 1, 1, 2, second);
  until(server, client, [&] { return server.kcp_pending() == 0; });
  bytes result;
  drain(client, result);
  require(result.empty(), "out-of-order chunk escaped its receive budget");
  server.send_message(1, 1, 1, 1, first);
  bytes expected = first;
  append(expected, second);
  until(server, client, [&] {
    drain(client, result);
    return result == expected;
  });
  // 两块加头共 32664B；重复块不得再占预算，读取后所有权应释放。
  server.send_message(1, 1, 1, 3, first);
  append(expected, first);
  until(server, client, [&] {
    drain(client, result);
    return result == expected;
  });
}

void test_reorder_limits() {
  {
    peer server;
    roost::detail::stream_transport client("127.0.0.1", server.port, 3,
                                           server.public_key, 32768, 1000);
    until(server, client, [&] { return client.connected(); });
    server.send_message(1, 1, 1, 2, bytes(16384, 2));
    server.send_message(1, 1, 1, 3, bytes(16384, 3));
    expect_receive_error(server, client, "session receive budget exhausted");
  }
  {
    peer server;
    roost::detail::stream_transport client("127.0.0.1", server.port, 3,
                                           server.public_key, 1u << 20, 1000);
    until(server, client, [&] { return client.connected(); });
    server.send_message(1, 1, 1, 4097, bytes{1});
    expect_receive_error(server, client, "session receive sequence gap");
  }
  {
    peer server;
    roost::detail::stream_transport client("127.0.0.1", server.port, 3,
                                           server.public_key, 1u << 20, 1000);
    until(server, client, [&] { return client.connected(); });
    server.send_message(1, 1, 1, 2, bytes{1});
    server.send_message(1, 1, 1, 2, bytes{2});
    expect_receive_error(server, client,
                         "conflicting session receive duplicate");
  }
  {
    peer server;
    roost::detail::stream_transport client("127.0.0.1", server.port, 1,
                                           server.public_key, 1u << 20, 1000);
    until(server, client, [&] { return client.connected(); });
    server.send_message(1, 1, 1, 2, bytes{1});
    expect_receive_error(server, client, "session receive sequence gap");
  }
}

void test_combined_receive_count() {
  peer server;
  roost::detail::stream_transport client("127.0.0.1", server.port, 3,
                                         server.public_key, 1u << 20, 1000);
  until(server, client, [&] { return client.connected(); });
  for (uint64_t sequence = 1; sequence <= 2048; ++sequence)
    server.send_message(1, 1, 1, sequence, bytes{1});
  until(server, client, [&] { return server.client_ack == 2048; });
  // 2048 块已连续但尚未读取，加 2048 块乱序正好占满共同条目预算。
  for (uint64_t sequence = 2050; sequence <= 4097; ++sequence)
    server.send_message(1, 1, 1, sequence, bytes{1});
  server.send_message(1, 1, 1, 2050, bytes{1});
  server.send_message(1, 3, 1);
  until(server, client, [&] { return server.tcp_pongs == 1; });
  require(server.client_ack == 2048, "receive count test lost its gap");
  server.send_message(1, 1, 1, 2049, bytes{1});
  expect_receive_error(server, client, "session receive budget exhausted");
}

void test_bulk_routing() {
  peer server;
  roost::detail::stream_transport client("127.0.0.1", server.port, 3,
                                         server.public_key, 1u << 20, 1000);
  until(server, client, [&] { return client.connected(); });
  const bytes small(16383, 3), bulk(16384 + 257, 9), threshold(16384, 5);
  require(client.write(small.data(), small.size()) == small.size(),
          "small write");
  require(client.write(bulk.data(), bulk.size()) == bulk.size(), "bulk write");
  require(client.write(small.data(), small.size()) == small.size(),
          "small tail");
  require(client.write(threshold.data(), threshold.size()) == threshold.size(),
          "threshold write");
  bytes expected = small;
  append(expected, bulk);
  append(expected, small);
  append(expected, threshold);
  until(server, client, [&] { return server.received == expected; });
  require(server.tcp_data_sequences == std::vector<uint64_t>({2, 3, 5}) &&
              server.udp_data_sequences == std::vector<uint64_t>({1, 4}),
          "bulk write or its short tail used the wrong carrier");
  require(client.active_link() == 2, "bulk TCP changed the Hybrid epoch");
}

void test_bulk_tcp_recovery(bool close_tcp) {
  peer server;
  server.acknowledge_tcp = false;
  roost::detail::stream_transport client("127.0.0.1", server.port, 3,
                                         server.public_key, 1u << 20, 1000);
  until(server, client, [&] { return client.connected(); });
  const bytes bulk(16384 + 257, 9), small(128, 3);
  require(client.write(bulk.data(), bulk.size()) == bulk.size(), "bulk write");
  require(client.write(small.data(), small.size()) == small.size(),
          "small write");
  until(server, client, [&] { return !server.tcp_data_sequences.empty(); });
  if (close_tcp)
    server.close_tcp();
  bytes expected = bulk;
  append(expected, small);
  until(server, client, [&] { return server.received == expected; });
  require(client.active_link() == 2, "TCP bulk recovery abandoned healthy UDP");
  const auto tcp_chunks = server.tcp_data_sequences.size();
  // 硬关闭永久禁 bulk TCP；软停顿只补发旧前缀，后续大块继续走 TCP。
  server.acknowledge_tcp = true;
  require(client.write(bulk.data(), bulk.size()) == bulk.size(), "second bulk");
  append(expected, bulk);
  until(server, client, [&] { return server.received == expected; });
  require(server.tcp_data_sequences.size() == tcp_chunks + (close_tcp ? 0 : 2),
          "soft rescue and hard TCP close used the same future route");
}

void test_bulk_rescue_does_not_capture_future_writes() {
  peer server;
  server.acknowledge_tcp = server.acknowledge_udp = false;
  roost::detail::stream_transport client("127.0.0.1", server.port, 3,
                                         server.public_key, 1u << 20, 1000);
  until(server, client, [&] { return client.connected(); });
  const bytes bulk(16384, 8);
  require(client.write(bulk.data(), bulk.size()) == bulk.size(), "first bulk");
  until(server, client, [&] {
    return std::count(server.udp_data_sequences.begin(),
                      server.udp_data_sequences.end(), 1) == 1;
  });
  require(client.write(bulk.data(), bulk.size()) == bulk.size(), "future bulk");
  until(server, client, [&] {
    return std::count(server.tcp_data_sequences.begin(),
                      server.tcp_data_sequences.end(), 2) == 1;
  });
  // 旧补发范围仍无 Session ACK。跨过另一轮 failover 时间，不能
  // 再次重放该序号、扩大范围到新 TCP 尾部，或误升级为 epoch2。
  const auto end = clock_type::now() + std::chrono::milliseconds(150);
  while (clock_type::now() < end)
    tick(server, client);
  require(client.active_link() == 2 &&
              server.udp_data_sequences == std::vector<uint64_t>({1}),
          "soft rescue repeated or captured a future TCP write");
}

void test_bulk_recovery_keeps_deadline() {
  peer server;
  server.timeout_units = 3;
  server.acknowledge_tcp = server.acknowledge_udp = false;
  roost::detail::stream_transport client("127.0.0.1", server.port, 3,
                                         server.public_key, 1u << 20, 1000);
  until(server, client, [&] { return client.connected(); });
  const bytes bulk(16384, 8);
  require(client.write(bulk.data(), bulk.size()) == bulk.size(), "bulk write");
  const auto start = clock_type::now();
  bool timed_out = false;
  try {
    while (clock_type::now() - start < std::chrono::seconds(1))
      tick(server, client);
  } catch (const std::runtime_error &error) {
    timed_out =
        std::strcmp(error.what(), "delivery acknowledgement timeout") == 0;
  }
  require(timed_out && client.active_link() == 2,
          "bulk recovery reset the deadline or selected stalled TCP again");
  require(clock_type::now() - start < std::chrono::milliseconds(500),
          "bulk recovery extended the original delivery deadline");
}

void test_udp_failure_with_mixed_pending() {
  peer server;
  server.acknowledge_udp = false;
  roost::detail::stream_transport client("127.0.0.1", server.port, 3,
                                         server.public_key, 1u << 20, 1000);
  until(server, client, [&] { return client.connected(); });
  const bytes small(128, 4), bulk(16384 + 257, 7);
  require(client.write(small.data(), small.size()) == small.size(),
          "small write");
  require(client.write(bulk.data(), bulk.size()) == bulk.size(), "bulk write");
  bytes expected = small;
  append(expected, bulk);
  // 先确认大块已在 TCP 上到达并被缺失的 seq=1 挡住。接管后，seq=1 一到便可
  // 交付完整字节流；seq=2/3 的重放副本可能仍在后续 TCP record 中。
  until(server, client, [&] {
    return std::count(server.tcp_data_sequences.begin(), server.tcp_data_sequences.end(), 3) == 1;
  });
  const auto deadline = clock_type::now() + std::chrono::seconds(2);
  while (server.received != expected) {
    require(clock_type::now() < deadline, "mixed takeover delivery deadline");
    client.step(1);
    // 一次只消费一个完整 record，确定性覆盖 TCP 把接管前缀和后续重放拆开交付的情况。
    server.poll(1);
  }
  std::cout << "mixed takeover at payload completion: seq2 copies="
            << std::count(server.tcp_data_sequences.begin(), server.tcp_data_sequences.end(), 2)
            << " seq3 copies="
            << std::count(server.tcp_data_sequences.begin(), server.tcp_data_sequences.end(), 3) << '\n';
  // 字节交付完成不等于全部重放副本已被 fixture 读取。用同一期限等实际检查的
  // 接管前沿；不能在 first gap 补齐时就断言后续 TCP record 已被读完。
  while (client.active_link() != 1 ||
         std::count(server.tcp_data_sequences.begin(), server.tcp_data_sequences.end(), 2) < 2 ||
         std::count(server.tcp_data_sequences.begin(), server.tcp_data_sequences.end(), 3) < 2) {
    require(clock_type::now() < deadline, "mixed pending data was not replayed on TCP takeover");
    client.step(1);
    server.poll(1);
  }
  std::cout << "mixed takeover replay observed: seq2 copies="
            << std::count(server.tcp_data_sequences.begin(), server.tcp_data_sequences.end(), 2)
            << " seq3 copies="
            << std::count(server.tcp_data_sequences.begin(), server.tcp_data_sequences.end(), 3) << '\n';
  require(server.received == expected,
          "mixed takeover duplicated stream bytes");
}
void test_legacy_direct_write() {
  peer server(true);
  roost::detail::stream_transport client("127.0.0.1", server.port, 0, "",
                                         1u << 20, 1000);
  until(server, client,
        [&] { return client.connected() && server.tcp != invalid_socket; });
  const bytes payload(8192, 37);
  require(client.write(payload.data(), payload.size()) == payload.size(),
          "legacy write size");
  // write 之后不调用客户端 step，服务器仍必须已经收到 socket 中的字节。
  const auto deadline = clock_type::now() + std::chrono::milliseconds(100);
  while (server.received.size() != payload.size() &&
         clock_type::now() < deadline) {
    server.poll();
    std::this_thread::sleep_for(std::chrono::milliseconds(1));
  }
  require(server.received == payload, "legacy write deferred until poll");
}
void test_ack_stall_takeover() {
  peer server;
  server.acknowledge_udp = false;
  roost::detail::stream_transport client("127.0.0.1", server.port, 3,
                                         server.public_key, 1u << 20, 1000);
  until(server, client, [&] { return client.connected(); });
  const bytes payload(8192, 23); // 小写入保留 UDP，验证其 ACK 停滞接管。
  require(client.write(payload.data(), payload.size()) == payload.size(),
          "hybrid write");
  const auto start = clock_type::now();
  until(server, client, [&] { return server.received == payload; });
  require(client.active_link() == 1 && server.saw_tcp_data,
          "session ACK stall did not promote TCP");
  require(server.udp_records >= 3 &&
              clock_type::now() - server.last_udp_packet <
                  std::chrono::milliseconds(75),
          "test must keep KCP traffic alive during Session ACK stall");
  require(clock_type::now() - start < std::chrono::seconds(1),
          "takeover missed failover deadline");
  const auto end = clock_type::now() + std::chrono::milliseconds(250);
  while (clock_type::now() < end)
    tick(server, client);
  require(server.received == payload, "takeover delivered duplicate bytes");
}
void test_standby_close() {
  peer server;
  roost::detail::stream_transport client("127.0.0.1", server.port, 3,
                                         server.public_key, 1u << 20, 1000);
  until(server, client, [&] { return client.connected(); });
  const bytes payload(128, 91);
  require(client.write(payload.data(), payload.size()) == payload.size(),
          "UDP write");
  until(server, client, [&] { return server.received == payload; });
  server.close_tcp();
  const auto end = clock_type::now() + std::chrono::milliseconds(350);
  while (clock_type::now() < end)
    tick(server, client);
  require(client.connected() && client.active_link() == 2,
          "standby close ended healthy UDP");
  require(client.write(payload.data(), payload.size()) == payload.size(),
          "UDP write after TCP close");
  until(server, client,
        [&] { return server.received.size() == 2 * payload.size(); });
}
void test_control_ack_bypasses_kcp_gap() {
  peer server;
  server.drop_kcp_push = true;
  roost::detail::stream_transport client("127.0.0.1", server.port, 3,
                                         server.public_key, 1u << 20, 1000);
  until(server, client, [&] { return client.connected(); });
  // 关闭备用链路，防止 TCP Pong 捎带的累计 ACK 掩盖 UDP 控制阻塞。
  server.close_tcp();
  const bytes payload(16, 71);
  const auto end = clock_type::now() + std::chrono::milliseconds(350);
  auto next_write = clock_type::now();
  size_t accepted = 0;
  while (clock_type::now() < end) {
    if (clock_type::now() >= next_write) {
      accepted += client.write(payload.data(), payload.size());
      next_write += std::chrono::milliseconds(20);
    }
    tick(server, client);
  }
  require(accepted >= 5 * payload.size(), "control test did not send data");
  require(client.active_link() == 2 && !server.saw_tcp_data,
          "Session controls were blocked behind missing KCP data");
  until(server, client, [&] { return server.received.size() == accepted; });
}
void test_standby_probe_waits_for_pong() {
  peer server;
  server.timeout_units = 3;
  server.respond_to_tcp_probe = false;
  roost::detail::stream_transport client("127.0.0.1", server.port, 3,
                                         server.public_key, 1u << 20, 1000);
  until(server, client, [&] { return server.tcp_pings == 1; });
  auto end = clock_type::now() + std::chrono::milliseconds(250);
  while (clock_type::now() < end)
    tick(server, client);
  require(server.tcp_pings == 1 && client.active_link() == 2,
          "standby TCP accumulated probes without a Pong");

  // 只有经过 TCP 返回的 Pong 才允许下一次探测；UDP Pong 一直正常。
  server.send_message(1, 4, 1);
  until(server, client, [&] { return server.tcp_pings == 2; });
  end = clock_type::now() + std::chrono::milliseconds(150);
  while (clock_type::now() < end)
    tick(server, client);
  require(server.tcp_pings == 2, "standby TCP did not wait for the next Pong");

  // 已在等备用 Pong 不能阻止 UDP 交付停滞后的接管。接管后主 TCP
  // 恢复正常探测，短会话连续运行超过 session_timeout 仍保持连接。
  server.acknowledge_udp = false;
  const bytes payload(128, 63);
  require(client.write(payload.data(), payload.size()) == payload.size(),
          "pending standby probe takeover write");
  until(server, client, [&] { return server.received == payload; });
  require(client.active_link() == 1 && server.saw_tcp_data,
          "pending standby probe prevented TCP takeover");
  server.respond_to_tcp_probe = true;
  const auto before = server.tcp_pings;
  end = clock_type::now() + std::chrono::milliseconds(350);
  while (clock_type::now() < end)
    tick(server, client);
  require(client.connected() && server.tcp_pings >= before + 3,
          "active TCP probe remained blocked after takeover");
}
void test_direct_control_authentication_and_replay() {
  peer server;
  server.respond_to_probe = false;
  roost::detail::stream_transport client("127.0.0.1", server.port, 3,
                                         server.public_key, 1u << 20, 1000);
  until(server, client, [&] { return server.udp_records != 0; });
  server.send_message(2, 3, 1);
  const auto ping = server.last_direct_record;
  until(server, client, [&] { return server.udp_pongs == 1; });
  server.send_udp_record(ping);
  server.send_udp_record(ping);
  server.send_message(2, 3, 1);
  until(server, client, [&] { return server.udp_pongs >= 2; });
  require(server.udp_pongs == 2, "replayed UDP control was processed again");

  bytes invalid_ack(32);
  invalid_ack[0] = 2;
  put32(invalid_ack.data() + 4, 1);
  put64(invalid_ack.data() + 16, 1); // 客户端从未发出这个数据序号。
  auto tampered = server.authenticate_udp(invalid_ack, 0);
  tampered[5] = 1; // 只改记录类型，不能把认证的 KCP 记录变成直接控制。
  server.send_udp_record(tampered);
  server.send_message(2, 3, 1);
  until(server, client, [&] { return server.udp_pongs >= 3; });
  require(client.connected() && client.active_link() == 2,
          "unauthenticated UDP record flag was accepted");
}
void test_invalid_direct_control(uint8_t kind, uint32_t epoch, uint64_t seq,
                                 uint64_t ack, uint8_t flags,
                                 const char *expected) {
  peer server;
  roost::detail::stream_transport client("127.0.0.1", server.port, 3,
                                         server.public_key, 1u << 20, 1000);
  until(server, client, [&] { return server.udp_records != 0; });
  bytes message(kind == 1 ? 33 : 32);
  message[0] = kind;
  put32(message.data() + 4, epoch);
  put64(message.data() + 8, seq);
  put64(message.data() + 16, ack);
  put32(message.data() + 24, uint32_t(message.size() - 32));
  server.send_udp_record(server.authenticate_udp(message, flags));
  bool rejected = false;
  try {
    const auto deadline = clock_type::now() + std::chrono::milliseconds(50);
    while (clock_type::now() < deadline)
      tick(server, client);
  } catch (const std::runtime_error &error) {
    if (std::strcmp(error.what(), expected) != 0)
      throw std::runtime_error(std::string("expected ") + expected + ": " +
                               error.what());
    rejected = true;
  }
  require(rejected, "invalid authenticated UDP control accepted");
}
void test_invalid_control(uint8_t kind, uint32_t epoch, unsigned mode) {
  peer server;
  roost::detail::stream_transport client("127.0.0.1", server.port, mode,
                                         server.public_key, 1u << 20, 1000);
  until(server, client, [&] { return client.connected(); });
  server.send_message(1, kind, epoch, kind == 1 ? 1 : 0,
                      kind == 1 ? bytes{1} : bytes{});
  bool rejected = false;
  try {
    const auto deadline = clock_type::now() + std::chrono::milliseconds(50);
    while (clock_type::now() < deadline)
      tick(server, client);
  } catch (const std::runtime_error &error) {
    rejected =
        std::strcmp(error.what(), kind == 1 ? "data received on standby link"
                                            : "invalid switch control") == 0;
  }
  require(rejected, "invalid control/link combination accepted");
}
// 服务端写完后关闭（关闭通知或 TCP EOF）：已收齐的数据仍要交给上层，读完再报告关闭。
void test_peer_close_delivers_received_data() {
  for (const bool eof : {false, true}) {
    peer server;
    roost::detail::stream_transport client("127.0.0.1", server.port, 1,
                                           server.public_key, 1u << 20, 1000);
    until(server, client, [&] { return client.connected(); });
    const bytes payload(64, 5);
    server.send_message(1, 1, 1, 1, payload);
    if (eof) {
      server.poll();
      server.finish_tcp();
    } else
      server.send_message(1, 6, 1);
    // 到达时间由调度决定，固定推进几轮再读会在慢机器上误报丢数据；边推进边读，收齐或超时为止。
    // 读完之前 step 不能报关闭，否则 until 里的 tick 会直接抛出，这条约束也由这里覆盖。
    bytes got;
    until(server, client, [&] {
      drain(client, got);
      return got.size() >= payload.size();
    });
    require(got == payload, "data received before the peer closed was lost");
    // 关闭通知或 EOF 可能比数据晚一轮才被处理，同样限时等待；报出的必须是关闭，别的错误都算失败。
    bool closed = false;
    for (const auto deadline = clock_type::now() + std::chrono::seconds(2);
         clock_type::now() < deadline;) {
      server.poll();
      try {
        client.step(0);
      } catch (const std::runtime_error &error) {
        closed = std::strcmp(error.what(), "transport session closed") == 0;
        break;
      }
      std::this_thread::sleep_for(std::chrono::milliseconds(1));
    }
    require(closed, "peer close not reported after the data was read");
  }
}
// 客户端已确认但上层还没读走的块必须通告给服务端，服务端据此限制继续写入。
void test_receive_window_reports_unread_chunks() {
  peer server;
  roost::detail::stream_transport client("127.0.0.1", server.port, 1,
                                         server.public_key, 1u << 20, 1000);
  until(server, client, [&] { return client.connected(); });
  server.send_message(1, 1, 1, 1, bytes(100, 1));
  server.send_message(1, 1, 1, 2, bytes(100, 2));
  for (int i = 0; i < 10; ++i)
    tick(server, client);
  server.send_message(1, 3, 1);
  until(server, client, [&] { return server.tcp_pongs >= 1; });
  require(server.client_held == 2, "unread chunks were not reported in the receive window");
  bytes got;
  drain(client, got);
  server.send_message(1, 3, 1);
  until(server, client, [&] { return server.tcp_pongs >= 2; });
  require(server.client_held == 0, "read chunks still reported as held");
}
// 服务端已确认但一直没读：客户端写满协商窗口后必须等待，服务端读走后再继续。
void test_peer_window_blocks_writes() {
  peer server;
  server.hold_reads = true;
  roost::detail::stream_transport client("127.0.0.1", server.port, 1,
                                         server.public_key, 64u << 10, 1000);
  until(server, client, [&] { return client.connected(); });
  const bytes block(16384, 7);
  bool blocked = false;
  for (uint64_t written = 0; written < 8 && !blocked; ++written) {
    blocked = client.write(block.data(), block.size()) == 0;
    if (!blocked)
      until(server, client, [&] { return server.received_sequence == written + 1; });
    for (int i = 0; i < 5; ++i)
      tick(server, client);
  }
  require(blocked, "writes ignored the peer's unread window");
  server.hold_reads = false;
  until(server, client, [&] { return client.write(block.data(), block.size()) != 0; });
}
void test_write_size_overflow() {
  peer server;
  roost::detail::stream_transport client("127.0.0.1", server.port, 1,
                                         server.public_key, 1u << 20, 1000);
  until(server, client, [&] { return client.connected(); });
  const uint8_t value = 0;
  bool rejected = false;
  try {
    client.write(&value, std::numeric_limits<size_t>::max());
  } catch (const std::runtime_error &) {
    rejected = true;
  }
  require(rejected, "oversized size_t write accepted");
}
void test_negotiated_timeouts() {
  {
    peer server;
    server.timeout_units = 200;
    server.failover_ms = 12000;
    roost::detail::stream_transport client("127.0.0.1", server.port, 3,
                                           server.public_key, 1u << 20, 1000);
    until(server, client, [&] { return client.connected(); });
    require(client.active_link() == 2, "long negotiated timeout rejected");
  }
  {
    peer server;
    server.timeout_units = 3;
    server.respond_to_probe = false;
    roost::detail::stream_transport client("127.0.0.1", server.port, 1,
                                           server.public_key, 1u << 20, 1000);
    until(server, client, [&] { return client.connected(); });
    const auto start = clock_type::now();
    bool timed_out = false;
    try {
      while (clock_type::now() - start < std::chrono::seconds(1))
        tick(server, client);
    } catch (const std::runtime_error &error) {
      timed_out = std::strcmp(error.what(), "TCP session timeout") == 0;
    }
    require(timed_out, "negotiated session timeout was ignored");
    require(clock_type::now() - start >= std::chrono::milliseconds(250),
            "negotiated timeout fired prematurely");
  }
}
} // namespace
void test_stock_kcp();
int main(int argc, char **argv) {
  // Pure codec, ACK state and stock KCP tests; no socket initialization or traffic.
  if (argc == 2 && std::strcmp(argv[1], "--kcp-baseline") == 0) {
    try {
      test_compact_wire();
      test_delivery_ack();
      test_standby_health();
      test_stock_kcp();
      std::cout << "native in-memory KCP baseline passed\n";
      return 0;
    } catch (const std::exception &e) {
      std::cerr << e.what() << '\n';
      return 1;
    }
  }
  // Do not fall through to loopback tests for unknown/retired focused flags.
  const bool schedule = argc == 2 && std::strcmp(argv[1], "--adapter-kcp-clock") == 0;
  if (argc != 1 && !schedule) return 2;
#ifdef _WIN32
  WSADATA data{};
  if (WSAStartup(MAKEWORD(2, 2), &data))
    return 1;
#endif
  try {
    if (schedule) {
      test_adapter_kcp_clock(false);
      test_adapter_kcp_clock(true);
      return 0;
    }
    test_compact_wire();
    test_delivery_ack();
    test_standby_health();
    test_stock_kcp();
    test_wakeup_coalescing_and_handoff();
    test_transport_consumes_wakeup();
    test_legacy_direct_write();
    test_buffered_receive_does_not_wait_for_socket();
    test_mixed_receive_order_and_takeover();
    test_bulk_lane_does_not_block_or_interleave_live();
    test_reorder_budget_and_duplicates();
    test_reorder_limits();
    test_combined_receive_count();
    test_bulk_routing();
    test_bulk_tcp_recovery(false);
    test_bulk_tcp_recovery(true);
    test_bulk_rescue_does_not_capture_future_writes();
    test_bulk_recovery_keeps_deadline();
    test_udp_failure_with_mixed_pending();
    test_ack_stall_takeover();
    test_control_ack_bypasses_kcp_gap();
    test_standby_probe_waits_for_pong();
    test_direct_control_authentication_and_replay();
    test_invalid_direct_control(1, 1, 1, 0, 1, "invalid direct UDP control");
    test_invalid_direct_control(5, 2, 0, 0, 1, "invalid direct UDP control");
    test_invalid_direct_control(6, 2, 0, 0, 1, "invalid direct UDP control");
    test_invalid_direct_control(2, 2, 0, 0, 1, "invalid direct UDP control");
    test_invalid_direct_control(2, 1, 1, 0, 1, "invalid dual message fields");
    test_invalid_direct_control(2, 1, 0, 1, 1, "ack beyond sent data");
    test_invalid_direct_control(2, 1, 0, 0, 3, "invalid UDP record flags");
    test_standby_close();
    test_invalid_control(5, 1, 3);
    test_invalid_control(5, 2, 1);
    test_write_size_overflow();
    test_negotiated_timeouts();
    test_peer_close_delivers_received_data();
    test_receive_window_reports_unread_chunks();
    test_peer_window_blocks_writes();
    test_raw_poll_waits_with_unread_data(false);
    test_raw_poll_waits_with_unread_data(true);
    std::cout << "legacy direct write, ACK-stall takeover, standby close, "
                 "v4 independent lanes/mixed ordering/bulk routing/recovery, "
                 "direct control isolation/authentication/replay, invalid "
                 "controls and size bounds passed\n";
  } catch (const std::exception &error) {
    std::cerr << error.what() << '\n';
    return 1;
  }
#ifdef _WIN32
  WSACleanup();
#endif
}
