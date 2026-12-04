#include "stream_transport.hpp"
#include "dual_compact.hpp"
#include "../third_party/kcp/ikcp.h"
#include "../third_party/monocypher/monocypher.h"
#include <algorithm>
#include <array>
#include <chrono>
#include <cstring>
#include <deque>
#include <limits>
#include <map>
#include <mutex>
#include <stdexcept>
#include <vector>
#ifdef _WIN32
#include <winsock2.h>
#include <ws2tcpip.h>

// BCrypt 需要前面 Win32 头提供的基础类型，保持包含顺序。
#include <bcrypt.h>
#else
#include <cerrno>
#include <fcntl.h>
#include <netdb.h>
#include <netinet/tcp.h>
#include <sys/select.h>
#include <sys/socket.h>
#include <unistd.h>
#endif

namespace roost::detail {
namespace {
using bytes = std::vector<uint8_t>;
using clock = std::chrono::steady_clock;
#ifdef _WIN32
using socket_type = SOCKET;
constexpr socket_type no_socket = INVALID_SOCKET;
void close_socket(socket_type s) {
  if (s != no_socket)
    closesocket(s);
}
bool blocked() {
  int e = WSAGetLastError();
  return e == WSAEWOULDBLOCK || e == WSAEINPROGRESS || e == WSAEINTR;
}
#else
using socket_type = int;
constexpr socket_type no_socket = -1;
void close_socket(socket_type s) {
  if (s != no_socket)
    ::close(s);
}
bool blocked() {
  return errno == EAGAIN || errno == EWOULDBLOCK || errno == EINPROGRESS ||
         errno == EINTR;
}
#endif
[[noreturn]] void fail(const char *reason) { throw std::runtime_error(reason); }
uint32_t get32(const uint8_t *p) {
  return uint32_t(p[0]) << 24 | uint32_t(p[1]) << 16 | uint32_t(p[2]) << 8 |
         p[3];
}
uint64_t get64(const uint8_t *p) {
  return uint64_t(get32(p)) << 32 | get32(p + 4);
}
void put32(uint8_t *p, uint32_t v) {
  for (int i = 3; i >= 0; --i) {
    p[i] = uint8_t(v);
    v >>= 8;
  }
}
void put64(uint8_t *p, uint64_t v) {
  for (int i = 7; i >= 0; --i) {
    p[i] = uint8_t(v);
    v >>= 8;
  }
}
void append(bytes &to, const uint8_t *p, size_t n) {
  if (n)
    to.insert(to.end(), p, p + n);
}
void append(bytes &to, const bytes &v) { append(to, v.data(), v.size()); }
void append(bytes &to, const char *s) {
  append(to, reinterpret_cast<const uint8_t *>(s), std::strlen(s));
}
bytes hash(size_t size, const bytes &data, const bytes &key = {}) {
  bytes out(size);
  crypto_blake2b_keyed(out.data(), size, key.data(), key.size(), data.data(),
                       data.size());
  return out;
}
bytes derive(const bytes &key, const char *label, size_t size = 32) {
  bytes data = key;
  append(data, label);
  return hash(size, data);
}
bytes parse_key(const std::string &text) {
  if (text.size() != 64)
    fail("dual transport requires a 32-byte hex server public key");
  bytes out(32);
  auto nibble = [](char c) -> unsigned {
    if (c >= '0' && c <= '9')
      return unsigned(c - '0');
    if (c >= 'a' && c <= 'f')
      return unsigned(c - 'a' + 10);
    if (c >= 'A' && c <= 'F')
      return unsigned(c - 'A' + 10);
    fail("invalid server public key");
  };
  for (size_t i = 0; i < 32; ++i)
    out[i] = uint8_t(nibble(text[i * 2]) * 16 + nibble(text[i * 2 + 1]));
  return out;
}
void random_bytes(uint8_t *out, size_t count) {
#ifdef _WIN32
  if (BCryptGenRandom(nullptr, out, ULONG(count),
                      BCRYPT_USE_SYSTEM_PREFERRED_RNG) != 0)
    fail("OS random failed");
#else
  int fd = ::open("/dev/urandom", O_RDONLY | O_CLOEXEC);
  if (fd < 0)
    fail("OS random unavailable");
  while (count) {
    auto n = ::read(fd, out, count);
    if (n < 0 && errno == EINTR)
      continue;
    if (n <= 0) {
      ::close(fd);
      fail("OS random failed");
    }
    out += n;
    count -= size_t(n);
  }
  ::close(fd);
#endif
}
uint32_t milliseconds() {
  return uint32_t(std::chrono::duration_cast<std::chrono::milliseconds>(
                      clock::now().time_since_epoch())
                      .count());
}
void nonblocking(socket_type fd) {
#ifdef _WIN32
  u_long one = 1;
  if (ioctlsocket(fd, FIONBIO, &one))
    fail("nonblocking socket failed");
#else
  if (fd >= FD_SETSIZE)
    fail("socket exceeds select capacity");
  const int flags = fcntl(fd, F_GETFL, 0);
  if (flags < 0 || fcntl(fd, F_SETFL, flags | O_NONBLOCK) < 0 ||
      fcntl(fd, F_SETFD, FD_CLOEXEC) < 0)
    fail("nonblocking socket failed");
#ifdef SO_NOSIGPIPE
  int one = 1;
  if (setsockopt(fd, SOL_SOCKET, SO_NOSIGPIPE, &one, sizeof(one)))
    fail("socket SIGPIPE protection failed");
#endif
#endif
}
// send 的返回值才表示旧 TCP 流已交给 socket；不能用内部排队冒充它。
int write_socket(socket_type socket, const uint8_t *data, size_t size) {
  int flags = 0;
#ifdef MSG_NOSIGNAL
  flags = MSG_NOSIGNAL;
#endif
  const int count =
      int(std::min(size, size_t(std::numeric_limits<int>::max())));
  return int(
      ::send(socket, reinterpret_cast<const char *>(data), count, flags));
}
constexpr size_t chunk_size = 16384, message_header = 32, record_header = 32;
constexpr size_t max_record = chunk_size + message_header + record_header + 16;
struct replay_window {
  uint64_t high = 0;
  std::array<uint64_t, 1024> seen{};
  bool allows(uint64_t n) const {
    return n && (n > high || high - n < seen.size()) &&
           seen[n % seen.size()] != n;
  }
  void add(uint64_t n) {
    seen[n % seen.size()] = n;
    high = std::max(high, n);
  }
};
using dual_wire::message;
bytes encode(const message &m, bool compact) {
  if (compact) return dual_wire::encode_message(m);
  bytes b(message_header);
  b[0] = m.kind;
  b[1] = m.lane;
  b[2] = m.more ? 1 : 0;
  put32(b.data() + 4, m.epoch);
  put64(b.data() + 8, m.seq);
  put64(b.data() + 16, m.ack);
  put32(b.data() + 24, uint32_t(m.data.size()));
  put32(b.data() + 28, m.held);
  append(b, m.data);
  return b;
}
message decode(const bytes &b, bool compact) {
  if (compact) return dual_wire::decode_message(b);
  if (b.size() < message_header || b.size() > message_header + chunk_size ||
      b[0] < 1 || b[0] > 6 || b[1] > 1 || b[2] > 1 || b[3] ||
      get32(b.data() + 24) != b.size() - message_header)
    fail("invalid dual message");
  message m{b[0], get32(b.data() + 4), get64(b.data() + 8),
            get64(b.data() + 16), bytes(b.begin() + message_header, b.end()), b[1], b[2] != 0,
            get32(b.data() + 28)};
  if (m.epoch < 1 || m.epoch > 2 || m.held > m.ack || m.held > 4096 ||
      (m.kind == 1 && (!m.seq || m.data.empty())) ||
      (m.kind != 1 && (m.seq || !m.data.empty() || m.more)))
    fail("invalid dual message fields");
  return m;
}
} // namespace

struct transport_wakeup::state {
  socket_type reader = no_socket, writer = no_socket;
  std::mutex mutex;
  bool pending = false;
#ifdef _WIN32
  bool winsock = false;
#endif
  ~state() {
    close_socket(reader);
    close_socket(writer);
#ifdef _WIN32
    if (winsock)
      WSACleanup();
#endif
  }
  void open() {
#ifdef _WIN32
    WSADATA data{};
    if (WSAStartup(MAKEWORD(2, 2), &data) != 0)
      fail("wake WSAStartup failed");
    winsock = true;
    // Windows select 只接受 SOCKET；loopback TCP 代替 POSIX socketpair。
    socket_type listener = ::socket(AF_INET, SOCK_STREAM, IPPROTO_TCP);
    if (listener == no_socket)
      fail("wake listen socket failed");
    try {
      sockaddr_in address{};
      address.sin_family = AF_INET;
      address.sin_addr.s_addr = htonl(INADDR_LOOPBACK);
      if (::bind(listener, reinterpret_cast<sockaddr *>(&address),
                 sizeof(address)) ||
          ::listen(listener, 1))
        fail("wake listen failed");
      int size = sizeof(address);
      if (getsockname(listener, reinterpret_cast<sockaddr *>(&address), &size))
        fail("wake local address failed");
      writer = ::socket(AF_INET, SOCK_STREAM, IPPROTO_TCP);
      if (writer == no_socket ||
          ::connect(writer, reinterpret_cast<sockaddr *>(&address), size))
        fail("wake connect failed");
      reader = ::accept(listener, nullptr, nullptr);
      if (reader == no_socket)
        fail("wake accept failed");
      int one = 1;
      if (setsockopt(writer, IPPROTO_TCP, TCP_NODELAY,
                     reinterpret_cast<const char *>(&one), sizeof(one)))
        fail("wake TCP_NODELAY failed");
    } catch (...) {
      close_socket(listener);
      throw;
    }
    close_socket(listener);
#else
    int sockets[2];
    if (::socketpair(AF_UNIX, SOCK_STREAM, 0, sockets))
      fail("wake socketpair failed");
    reader = sockets[0];
    writer = sockets[1];
#endif
    // 包含 FD_SETSIZE、close-on-exec 与 SIGPIPE 保护；部分初始化失败
    // 由 state 析构归还两端，不给失效描述符留下后续 notify 入口。
    nonblocking(reader);
    nonblocking(writer);
  }
};
transport_wakeup::transport_wakeup() : impl(std::make_unique<state>()) {
  impl->open();
}
transport_wakeup::~transport_wakeup() = default;
std::uintptr_t transport_wakeup::descriptor() const noexcept {
  return std::uintptr_t(impl->reader);
}
void transport_wakeup::notify() noexcept {
  std::lock_guard<std::mutex> lock(impl->mutex);
  if (impl->pending)
    return;
  const uint8_t token = 1;
  int count;
  do {
    count = write_socket(impl->writer, &token, 1);
#ifdef _WIN32
  } while (count < 0 && WSAGetLastError() == WSAEINTR);
#else
  } while (count < 0 && errno == EINTR);
#endif
  // 仅一次非阻塞写；资源瞬时错误仍由原 10ms timer 兜底，不忙等。
  impl->pending = count == 1;
}
void transport_wakeup::consume() noexcept {
  std::lock_guard<std::mutex> lock(impl->mutex);
  if (!impl->pending)
    return;
  uint8_t token;
  int count;
  do {
    count = int(::recv(impl->reader, reinterpret_cast<char *>(&token), 1, 0));
#ifdef _WIN32
  } while (count < 0 && WSAGetLastError() == WSAEINTR);
#else
  } while (count < 0 && errno == EINTR);
#endif
  if (count == 1)
    impl->pending = false;
}

// 已收齐、等 read 取走的块；读完后按 lane/seq 推进接收窗口。mode=0 时只用 data。
struct ready_chunk {
  bytes data;
  uint64_t seq = 0;
  uint8_t lane = 0;
};

// 两条通道各自拥有可靠顺序；共享 Session 的身份、期限和总驻留额度。
struct ordered_lane {
  struct sent {
    uint64_t seq;
    bytes data;
    bool prefer_tcp = false, sent_tcp = false, more = false;
  };
  struct received_chunk {
    bytes data;
    uint64_t seq = 0;
    bool more = false;
  };
  std::deque<sent> tx;
  std::map<uint64_t, received_chunk> pending_rx;
  std::deque<ready_chunk> assembling;
  uint64_t tx_seq = 0, tx_ack = 0, recv_seq = 0, sent_seq = 0, highest_sent = 0;
  uint64_t rescue_through = 0;
  bool ack_pending = false, kcp_pending_flush = false;
  dual_wire::delivery_ack delivery_ack;
  clock::time_point last_ack = clock::now();
  ikcpcb *kcp = nullptr;
  // 接收侧：应用已读走的最高序号，及上次主动通告后读走的量（攒够窗口四分之一才补发 ACK）。
  uint64_t consumed = 0;
  size_t freed_bytes = 0, freed_chunks = 0;
  // 发送侧：对端已确认但还没读走的块大小，序号为 (tx_ack-size, tx_ack]；与未确认块一起计入写入准入。
  std::deque<size_t> peer_held;
  bool window_wanted = false;
  clock::time_point last_window_probe{};
};

struct stream_transport::state : ordered_lane {
  ordered_lane bulk;
  size_t rx_chunks = 0;
  ordered_lane &lane(unsigned id) { return id ? bulk : *this; }

  unsigned mode, active;
  socket_type tcp = no_socket, udp = no_socket;
  bool tcp_connected = false, ready = false, udp_failed = false, compact = false;
  // 对端已正常关闭（msgClose 或 TCP EOF）：不再做网络 I/O，read 交付完已收齐的数据后报告关闭。
  bool peer_closed = false;
  size_t max_buffer, tx_bytes = 0, rx_bytes = 0, tcp_offset = 0, rx_offset = 0;
  size_t peer_held_bytes = 0;
  uint32_t epoch = 1, failover_ms = 750, session_timeout_ms = 10000;
  clock::time_point deadline,
      last_udp = clock::now(), last_tcp = clock::now(),
      next_probe = clock::now(), next_hello = clock::now();
  std::array<uint8_t, 128> hello{};
  bytes master, id;
  std::array<bytes, 2> send_keys, recv_keys;
  std::array<uint64_t, 2> counters{};
  std::array<replay_window, 2> replay{};
  std::deque<bytes> tcp_queue;
  std::deque<ready_chunk> rx;
  bytes tcp_input;
  bool standby_probe_pending = false;
  clock::time_point next_standby_probe{};
  bool bulk_tcp_disabled = false;
  transport_wakeup *wakeup = nullptr;
  // KCP 由各自的 ordered_lane 持有。
#ifdef _WIN32
  bool winsock = false;
#endif
  state(unsigned m, size_t limit, uint32_t timeout)
      : mode(m), active(m == 3 ? 2 : m), max_buffer(limit),
        deadline(clock::now() + std::chrono::milliseconds(timeout)) {}
  ~state() {
    try {
      notify_close();
    } catch (...) {
    }
    if (kcp) ikcp_release(kcp);
    if (bulk.kcp) ikcp_release(bulk.kcp);
    close_socket(tcp);
    close_socket(udp);
    crypto_wipe(master.data(), master.size());
    for (auto &key : send_keys)
      crypto_wipe(key.data(), key.size());
    for (auto &key : recv_keys)
      crypto_wipe(key.data(), key.size());
#ifdef _WIN32
    if (winsock)
      WSACleanup();
#endif
  }
  void open(const std::string &address, uint16_t port,
            const std::string &server_key) {
#ifdef _WIN32
    WSADATA data{};
    if (WSAStartup(MAKEWORD(2, 2), &data) != 0)
      fail("WSAStartup failed");
    winsock = true;
#endif
    if (mode > 3 || max_buffer < chunk_size + message_header ||
        max_buffer > 64u * 1024 * 1024 || !port || address.empty())
      fail("invalid transport options");
    addrinfo hints{};
    hints.ai_socktype = SOCK_STREAM;
    hints.ai_flags = AI_NUMERICHOST | AI_NUMERICSERV;
    addrinfo *list = nullptr;
    if (getaddrinfo(address.c_str(), std::to_string(port).c_str(), &hints,
                    &list))
      fail("numeric endpoint required");
    std::unique_ptr<addrinfo, decltype(&freeaddrinfo)> addresses(list,
                                                                 freeaddrinfo);
    if (mode != 2) {
      tcp = ::socket(list->ai_family, SOCK_STREAM, 0);
      if (tcp == no_socket)
        fail("TCP socket failed");
      nonblocking(tcp);
      int one = 1;
      if (setsockopt(tcp, IPPROTO_TCP, TCP_NODELAY,
                     reinterpret_cast<const char *>(&one), sizeof(one)))
        fail("TCP_NODELAY failed");
      tcp_connected = ::connect(tcp, list->ai_addr, int(list->ai_addrlen)) == 0;
      if (!tcp_connected && !blocked())
        fail("TCP connect failed");
    }
    if (mode == 2 || mode == 3) {
      udp = ::socket(list->ai_family, SOCK_DGRAM, 0);
      if (udp == no_socket)
        fail("UDP socket failed");
      nonblocking(udp);
      if (::connect(udp, list->ai_addr, int(list->ai_addrlen)) != 0 &&
          !blocked())
        fail("UDP connect failed");
    }
    if (!mode) {
      ready = tcp_connected;
      return;
    }
    auto server = parse_key(server_key);
    bytes secret(32), pub(32), shared(32);
    random_bytes(secret.data(), 32);
    crypto_x25519_public_key(pub.data(), secret.data());
    crypto_x25519(shared.data(), secret.data(), server.data());
    crypto_wipe(secret.data(), secret.size());
    if (std::all_of(shared.begin(), shared.end(),
                    [](uint8_t v) { return v == 0; }))
      fail("invalid X25519 server key");
    std::copy_n(reinterpret_cast<const uint8_t *>("RH04"), 4, hello.data());
    hello[4] = 1;
    hello[5] = uint8_t(mode);
    std::copy(pub.begin(), pub.end(), hello.begin() + 8);
    random_bytes(hello.data() + 40, 16);
    put32(hello.data() + 88, uint32_t(max_buffer));
    bytes material;
    append(material, "roost-dual-v4");
    append(material, shared);
    append(material, pub);
    append(material, server);
    append(material, hello.data() + 40, 16);
    master = hash(32, material);
    crypto_wipe(shared.data(), shared.size());
    crypto_wipe(material.data(), material.size());
    sign_hello();
    if (mode != 2)
      tcp_queue.emplace_back(hello.begin(), hello.end());
  }
  void sign_hello() {
    std::memcpy(hello.data() + 92, "RC01", 4); // Open 和从 Cookie 恢复的 Confirm 都要签入能力。
    auto mac = hash(32, bytes(hello.begin(), hello.begin() + 96), master);
    std::copy(mac.begin(), mac.end(), hello.begin() + 96);
  }
  bool accept_hello(const uint8_t *p) {
    if (std::memcmp(p, "RH04", 4) || p[5] != mode ||
        (p[4] != 4 && (p[6] || p[7])) ||
        std::memcmp(p + 8, hello.data() + 8, 48))
      return false;
    auto mac = hash(32, bytes(p, p + 96), master);
    if (crypto_verify32(mac.data(), p + 96))
      return false;
    if (p[4] == 2 && mode == 2) {
      std::copy_n(p, 128, hello.data());
      hello[4] = 3;
      sign_hello();
      next_hello = clock::now();
      return true;
    }
    if (p[4] != 4)
      return false;
    auto capacity = get32(p + 88);
    const uint32_t negotiated = get32(p + 92);
    compact = (negotiated & 0x80000000u) != 0;
    failover_ms = negotiated & 0x7fffffffu;
    session_timeout_ms = (uint32_t(p[6]) << 8 | p[7]) * 100;
    if (capacity < chunk_size + message_header || capacity > max_buffer ||
        failover_ms < 100 || failover_ms >= session_timeout_ms ||
        session_timeout_ms > 300000)
      fail("invalid dual negotiation");
    max_buffer = capacity;
    bytes material = master;
    append(material, p + 56, 32);
    append(material, "session");
    auto key = hash(32, material);
    id = derive(key, "id", 16);
    send_keys = {derive(key, "c2s-tcp"), derive(key, "c2s-udp")};
    recv_keys = {derive(key, "s2c-tcp"), derive(key, "s2c-udp")};
    crypto_wipe(key.data(), key.size());
    crypto_wipe(material.data(), material.size());
    if (mode != 1) ensure_kcp(0);
    ready = true;
    last_udp = last_tcp = last_ack = bulk.last_ack = clock::now();
    return true;
  }
  ikcpcb *ensure_kcp(unsigned lane_id) {
    auto &stream = lane(lane_id);
    if (stream.kcp) return stream.kcp;
    uint32_t conv = (uint32_t(id[0]) | uint32_t(id[1]) << 8 |
                    uint32_t(id[2]) << 16 | uint32_t(id[3]) << 24) ^ (lane_id << 31);
    stream.kcp = ikcp_create(conv, this);
    if (!stream.kcp) fail("KCP allocation failed");
    ikcp_setoutput(stream.kcp, &output);
    ikcp_setmtu(stream.kcp, 1152);
    ikcp_wndsize(stream.kcp, 128, 128);
    ikcp_nodelay(stream.kcp, 1, 10, 2, 0);
    return stream.kcp;
  }
  bytes seal(unsigned link, const bytes &plain, uint8_t flags = 0) {
    size_t i = link - 1;
    if (counters[i] == std::numeric_limits<uint64_t>::max())
      fail("transport nonce exhausted");
    ++counters[i];
    bytes b;
    b.reserve(record_header + plain.size() + 16);
    if (compact) {
      dual_wire::append_header(b, link, flags, id, counters[i]);
    } else {
      b.resize(record_header);
      std::memcpy(b.data(), "RD04", 4);
      b[4] = uint8_t(link);
      b[5] = flags;
      std::copy(id.begin(), id.end(), b.begin() + 8);
      put64(b.data() + 24, counters[i]);
    }
    const size_t header = b.size();
    b.resize(header + plain.size() + 16);
    std::array<uint8_t, 24> nonce{};
    put64(nonce.data() + 16, counters[i]);
    crypto_aead_lock(b.data() + header, b.data() + header + plain.size(),
                     send_keys[i].data(), nonce.data(), b.data(), header,
                     plain.data(), plain.size());
    return b;
  }
  bool unseal(unsigned link, const uint8_t *p, size_t size, bytes &plain) {
    if (size > max_record) return false;
    uint64_t seq;
    size_t header = record_header;
    if (compact) {
      header = dual_wire::read_header(link, p, size, id, seq);
      if (!header) return false;
    } else {
      if (size < header + 16 || std::memcmp(p, "RD04", 4) || p[4] != link ||
          p[6] || p[7] || std::memcmp(p + 8, id.data(), 16))
        return false;
      seq = get64(p + 24);
    }
    size_t i = link - 1;
    if (!replay[i].allows(seq)) return false;
    std::array<uint8_t, 24> nonce{};
    put64(nonce.data() + 16, seq);
    plain.resize(size - header - 16);
    if (crypto_aead_unlock(plain.data(), p + size - 16, recv_keys[i].data(),
                           nonce.data(), p, header, p + header, plain.size()))
      return false;
    replay[i].add(seq);
    return true;
  }
  static int output(const char *p, int size, ikcpcb *source, void *user) {
    auto &s = *static_cast<state *>(user);
    if (s.udp_failed)
      return 0;
    try {
      s.send_udp(bytes(reinterpret_cast<const uint8_t *>(p),
                       reinterpret_cast<const uint8_t *>(p) + size),
                 source == s.bulk.kcp ? 2 : 0);
    } catch (...) {
      s.udp_failed = true;
    }
    return 0;
  }
  // 尽力通知服务端正常关闭，对端读完已收到的数据后结束会话；不等待未确认数据送达。
  void notify_close() {
    if (!ready || !mode || peer_closed)
      return;
    const auto close = encode(message{6, epoch, 0, 0, {}}, compact);
    if (tcp != no_socket && tcp_connected && tcp_queue.empty()) {
      auto b = seal(1, close);
      bytes frame(4);
      put32(frame.data(), uint32_t(b.size()));
      append(frame, b);
      write_socket(tcp, frame.data(), frame.size());
    }
    if (udp != no_socket && epoch == 1 && !udp_failed)
      for (int i = 0; i < 2; ++i)
        send_udp(close, 1);
  }
  // 填入本端在 m.lane 上已确认未读的块数；ack 总是该 lane 当时的 recv_seq。
  message with_window(message m) {
    m.held = uint32_t(m.ack - std::min(lane(m.lane).consumed, m.ack));
    return m;
  }
  bool send_udp(const bytes &plain, uint8_t flags) {
    if (udp == no_socket || udp_failed)
      return false;
    auto b = seal(2, plain, flags);
    // ENOBUFS、ICMP 不可达等发送错误按丢包处理，链路是否失效由期限判断。
    const int n = int(::send(udp, reinterpret_cast<const char *>(b.data()),
                             int(b.size()), 0));
    return n == int(b.size());
  }
  bool send_tcp(const message &m) {
    if (tcp == no_socket || !tcp_connected || tcp_queue.size() >= 8)
      return false;
    auto b = seal(1, encode(with_window(m), compact));
    bytes frame(4);
    put32(frame.data(), uint32_t(b.size()));
    append(frame, b);
    tcp_queue.push_back(std::move(frame));
    return true;
  }
  bool send_message(const message &m) {
    if (mode == 1 || epoch == 2)
      return send_tcp(m);
    if (!kcp)
      return false;
    auto b = encode(with_window(m), compact);
    // 累计确认和探测不占 KCP 的有序数据窗口；它们可丢失，后续消息
    // 会捎带更新的确认。认证、计数器和防重放仍与 UDP 数据共用。
    if (m.kind >= 2 && m.kind <= 4)
      return send_udp(b, true);
    auto &stream = lane(m.lane);
    auto *channel = ensure_kcp(m.lane);
    if (ikcp_waitsnd(channel) >= 128 ||
        ikcp_send(channel, reinterpret_cast<const char *>(b.data()),
                  int(b.size())) < 0)
      return false;
    stream.kcp_pending_flush = true;
    return true;
  }
  void switch_tcp() {
    if (epoch == 2)
      return;
    if (mode != 3 || tcp == no_socket || !tcp_connected)
      fail("UDP unavailable and no standby TCP");
    epoch = 2;
    active = 1;
    sent_seq = bulk.sent_seq = 0;
    ack_pending = bulk.ack_pending = true;
    // 接管给 TCP 完整的确认期限；旧 UDP 的停滞不能立即耗尽续传机会。
    last_ack = bulk.last_ack = last_tcp = clock::now();
    udp_failed = true;
    close_socket(udp);
    udp = no_socket;
    if (kcp) {
      ikcp_release(kcp);
      kcp = nullptr;
    }
    if (bulk.kcp) { ikcp_release(bulk.kcp); bulk.kcp = nullptr; }
    send_tcp(message{5, 2, 0, recv_seq, {}});
  }
  void disable_bulk_tcp() {
    if (bulk_tcp_disabled)
      return;
    // TCP 硬关闭只作一次永久退让，不延长交付期限。已发出的块仍由
    // Session ACK 持有，重放全部未确认块；接收端吸收旧副本。
    bulk_tcp_disabled = true;
    sent_seq = bulk.sent_seq = 0;
  }
  void rescue_bulk_tcp(ordered_lane &stream) {
    // 软停顿只补发当前未确认范围；后续大块仍可利用 TCP。该前缀
    // 确认前不扩大范围或重复重置发送前沿，也不延长原交付期限。
    stream.rescue_through = stream.tx.back().seq;
    stream.sent_seq = 0;
  }
  bool compact_kcp() const { return compact && epoch == 1 && mode != 1 && kcp; }
  void flush_delivery_ack(ordered_lane &s, uint8_t lane_id) {
    if (!s.ack_pending) return;
    const bool delay = compact_kcp();
    if (!s.delivery_ack.ready(s.recv_seq, clock::now(), failover_ms, delay)) return;
    if (send_message(message{2, epoch, 0, s.recv_seq, {}, lane_id})) {
      s.ack_pending = false;
      s.delivery_ack.sent(s.recv_seq);
    }
  }
  void receive(message m, unsigned link) {
    auto &stream = lane(m.lane);
    if (m.kind == 5 && (m.epoch != 2 || link != 1 || mode != 3))
      fail("invalid switch control");
    if (m.epoch == 2) {
      if (link != 1 || mode != 3)
        fail("invalid switch epoch");
      switch_tcp();
    } else if (epoch == 2)
      return;
    if (m.kind == 1 && link != active && !(mode == 3 && epoch == 1))
      fail("data received on standby link");
    if (m.ack > stream.highest_sent)
      fail("ack beyond sent data");
    if (m.ack > stream.tx_ack) {
      stream.tx_ack = m.ack;
      stream.last_ack = clock::now();
      while (!stream.tx.empty() && stream.tx.front().seq <= stream.tx_ack) {
        const size_t size = stream.tx.front().data.size() + message_header;
        tx_bytes -= size;
        stream.peer_held.push_back(size);
        peer_held_bytes += size;
        stream.tx.pop_front();
      }
    }
    // ack-held 之前的块已被对端读走；旧消息算出的值落后时忽略。
    const uint64_t consumed = m.ack - m.held;
    const uint64_t known = stream.tx_ack - stream.peer_held.size();
    for (uint64_t n = consumed > known ? consumed - known : 0; n && !stream.peer_held.empty(); --n) {
      peer_held_bytes -= stream.peer_held.front();
      stream.peer_held.pop_front();
    }
    if (stream.peer_held.empty())
      stream.window_wanted = false;
    if (m.kind == 1) {
      if (m.seq <= stream.recv_seq) {
        stream.ack_pending = true;
        return;
      }
      if (m.seq - stream.recv_seq > 4096 || (mode != 3 && m.seq != stream.recv_seq + 1))
        fail("session receive sequence gap");
      auto duplicate = stream.pending_rx.find(m.seq);
      if (duplicate != stream.pending_rx.end()) {
        if (duplicate->second.data != m.data || duplicate->second.more != m.more)
          fail("conflicting session receive duplicate");
        stream.ack_pending = true;
        return;
      }
      if (rx_bytes + m.data.size() + message_header > max_buffer ||
          rx_chunks >= 4096)
        fail("session receive budget exhausted");
      rx_bytes += m.data.size() + message_header;
      ++rx_chunks;
      if (m.seq != stream.recv_seq + 1) {
        stream.pending_rx.emplace(m.seq, received_chunk{std::move(m.data), m.seq, m.more});
        stream.ack_pending = true;
        return;
      }
      stream.recv_seq = m.seq;
      append_received(stream, m.lane, received_chunk{std::move(m.data), m.seq, m.more});
      // 移动连续前缀只转交所有权，不重复计费；切换 epoch 也保留
      // 已认证的乱序块，直到缺口补齐后再交给上层字节流。
      while (!stream.pending_rx.empty() && stream.pending_rx.begin()->first == stream.recv_seq + 1) {
        auto next = stream.pending_rx.begin();
        stream.recv_seq = next->first;
        append_received(stream, m.lane, std::move(next->second));
        stream.pending_rx.erase(next);
      }
      stream.ack_pending = true;
    } else if (m.kind == 3) {
      message reply{4, epoch, 0, stream.recv_seq, {}, m.lane};
      if (link == 1)
        send_tcp(reply);
      else
        send_message(reply);
    } else if (m.kind == 4 && link == 1) {
      standby_probe_pending = false;
    } else if (m.kind == 6)
      peer_closed = true;
  }
  void append_received(ordered_lane &stream, uint8_t lane_id, received_chunk part) {
    stream.assembling.push_back(ready_chunk{std::move(part.data), part.seq, lane_id});
    if (!part.more) {
      while (!stream.assembling.empty()) {
        rx.push_back(std::move(stream.assembling.front()));
        stream.assembling.pop_front();
      }
    }
  }
  // graceful 表示对端正常关闭（EOF）：会话以 TCP 为承载时，已收齐的数据仍交给 read。
  void lose_tcp(bool graceful) {
    close_socket(tcp);
    tcp = no_socket;
    tcp_connected = false;
    tcp_queue.clear();
    tcp_input.clear();
    tcp_offset = 0;
    if (!ready || mode != 3 || epoch == 2) {
      if (graceful && ready) {
        peer_closed = true;
        return;
      }
      fail("TCP link closed");
    }
    disable_bulk_tcp();
  }
  void parse_tcp() {
    if (!ready && mode) {
      if (tcp_input.size() < 128)
        return;
      if (!accept_hello(tcp_input.data()))
        fail("server transport identity rejected");
      tcp_input.erase(tcp_input.begin(), tcp_input.begin() + 128);
    }
    if (!mode) {
      if (!tcp_input.empty()) {
        if (rx_bytes + tcp_input.size() > max_buffer)
          fail("receive queue exhausted");
        rx_bytes += tcp_input.size();
        rx.push_back(ready_chunk{std::move(tcp_input)});
        tcp_input.clear();
      }
      return;
    }
    size_t offset = 0;
    while (tcp_input.size() - offset >= 4) {
      auto size = get32(tcp_input.data() + offset);
      if (size < (compact ? 23u : 48u) || size > max_record)
        fail("invalid transport record length");
      if (tcp_input.size() - offset < size + 4)
        break;
      const auto *record = tcp_input.data() + offset + 4;
      bytes plain;
      if (!unseal(1, record, size, plain))
        fail("invalid TCP record authentication");
      if (record[5] != 0)
        fail("invalid TCP record flags");
      last_tcp = clock::now();
      receive(decode(plain, compact), 1);
      offset += size + 4;
      if (peer_closed)
        break;
    }
    tcp_input.erase(tcp_input.begin(), tcp_input.begin() + offset);
  }
  void read_udp() {
    std::array<uint8_t, 2048> b{};
    for (int i = 0; i < 128; ++i) {
      int n = int(
          ::recv(udp, reinterpret_cast<char *>(b.data()), int(b.size()), 0));
      if (n < 0)
        break; // ICMP 不可达等错误按丢包处理，由期限判断链路失效。
      if (!n)
        break;
      if (!ready) {
        if (mode == 2 && n == 128)
          accept_hello(b.data());
        continue;
      }
      if (epoch == 2 || !kcp || n > 1200)
        continue;
      bytes plain;
      if (!unseal(2, b.data(), size_t(n), plain))
        continue;
      if (b[5] > 2)
        fail("invalid UDP record flags");
      if (b[5] == 1) {
        auto control = decode(plain, compact);
        if (control.epoch != 1 || control.kind < 2 || (control.kind > 4 && control.kind != 6))
          fail("invalid direct UDP control");
        receive(std::move(control), 2);
        last_udp = clock::now();
        if (peer_closed)
          return;
        continue;
      }
      const uint8_t lane_id = b[5] == 2 ? 1 : 0;
      auto &stream = lane(lane_id);
      auto *channel = ensure_kcp(lane_id);
      if (ikcp_input(channel, reinterpret_cast<const char *>(plain.data()),
                     long(plain.size())) < 0)
        continue;
      stream.kcp_pending_flush = true;
      last_udp = clock::now();
      while (epoch == 1) {
        int size = ikcp_peeksize(channel);
        if (size < 0)
          break;
        if (size > int(chunk_size + message_header))
          fail("oversize KCP message");
        bytes data(size);
        if (ikcp_recv(channel, reinterpret_cast<char *>(data.data()), size) != size)
          fail("invalid KCP message");
        auto message = decode(data, compact);
        if (message.lane != lane_id) fail("KCP lane mismatch");
        receive(std::move(message), 2);
        if (peer_closed)
          return;
      }
    }
  }
  void flush_tcp() {
    while (tcp != no_socket && tcp_connected && !tcp_queue.empty()) {
      auto &b = tcp_queue.front();
      int n = write_socket(tcp, b.data() + tcp_offset, b.size() - tcp_offset);
      if (n < 0) {
        if (!blocked())
          lose_tcp(false);
        return;
      }
      if (!n)
        return;
      tcp_offset += size_t(n);
      if (tcp_offset == b.size()) {
        tcp_queue.pop_front();
        tcp_offset = 0;
      }
    }
  }
  void pump() {
    auto now = clock::now();
    if (!ready) {
      if (now >= deadline)
        fail("transport connect timeout");
      if (mode == 2 && now >= next_hello) {
        int n = int(::send(udp, reinterpret_cast<const char *>(hello.data()),
                           int(hello.size()), 0));
        if (n < 0 && !blocked())
          fail("UDP handshake send failed");
        next_hello = now + std::chrono::milliseconds(250);
      }
      return;
    }
    if (!mode)
      return;
    // 两处检查共享本次 pump 的时刻，不能在探测判定之后另读时钟跨过切换门限。
    auto age = [now](clock::time_point t) {
      return std::chrono::duration_cast<std::chrono::milliseconds>(now - t).count();
    };
    const bool udp_stalled = udp_failed || age(last_udp) >= failover_ms;
    if (mode != 1 && epoch == 1 && udp_stalled) {
      if (mode == 3) switch_tcp();
      else if (udp_failed || age(last_udp) >= session_timeout_ms) fail("UDP session timeout");
    }
    if ((mode == 1 || epoch == 2) && age(last_tcp) >= session_timeout_ms)
      fail("TCP session timeout");
    pump_lane(*this, 0);
    pump_lane(bulk, 1);
    if (now >= next_probe) {
      message ping{3, epoch, 0, recv_seq, {}};
      const unsigned probe_ms = std::min(100u, failover_ms / 4);
      // 活跃 UDP 流量已经证明链路可达；空闲时才补探测，避免每条
      // 连接稳定增加 Ping/Pong 包。备用 TCP 仍独立探活。
      if (active == 1 || age(last_udp) >= probe_ms)
        send_message(ping);
      // 备用 TCP 只保留一个等待 Pong 的探测。链路停滞时不能把旧
      // Ping/Pong 不断写到接管屏障之前；主 TCP 探活不受此等待限制。
      if (mode == 3 && epoch == 1 && tcp != no_socket &&
          !standby_probe_pending && (!compact || now >= next_standby_probe)) {
        standby_probe_pending = send_tcp(ping);
        if (standby_probe_pending)
          next_standby_probe = now + std::chrono::milliseconds(failover_ms);
      }
      // 最短允许的接管期限为 100ms，探测必须留出往返与 KCP update 的余量。
      next_probe = now + std::chrono::milliseconds(probe_ms);
    }
    for (auto *stream : {static_cast<ordered_lane *>(this), &bulk}) {
      if (!stream->kcp) continue;
      ikcp_update(stream->kcp, milliseconds());
      if (stream->kcp_pending_flush) {
        stream->kcp_pending_flush = false;
        ikcp_flush(stream->kcp);
      }
      if (stream->delivery_ack.piggyback_transmitted(stream->kcp->nsnd_que)) {
        stream->ack_pending = false;
        stream->delivery_ack.sent(stream->recv_seq);
      }
    }
  }
  void pump_lane(ordered_lane &stream, uint8_t lane_id) {
    auto age = [](clock::time_point t) {
      return std::chrono::duration_cast<std::chrono::milliseconds>(clock::now() - t).count();
    };
    // 本端读走的量攒够窗口四分之一就补发 ACK；写入被对端窗口挡住时按探活间隔发本 lane 的
    // Ping，Pong 带回对端最新 held，通告丢失也不会一直等下去。
    if (stream.freed_chunks && (stream.freed_bytes >= max_buffer / 4 || stream.freed_chunks >= 1024)) {
      stream.freed_bytes = stream.freed_chunks = 0;
      stream.ack_pending = true;
    }
    if (stream.window_wanted && !stream.peer_held.empty() &&
        age(stream.last_window_probe) >= std::min(100u, failover_ms / 4) &&
        send_message(message{3, epoch, 0, stream.recv_seq, {}, lane_id}))
      stream.last_window_probe = clock::now();
    if (!stream.tx.empty() && mode == 3 && epoch == 1 &&
        age(stream.last_ack) >= failover_ms && !bulk_tcp_disabled &&
        tcp != no_socket && stream.tx.front().seq > stream.rescue_through) {
      const auto &head = stream.tx.front();
      const bool head_tcp = head.seq <= stream.sent_seq ? head.sent_tcp : head.prefer_tcp && tcp_connected;
      if (head_tcp) rescue_bulk_tcp(stream);
      else if (tcp_connected) switch_tcp();
    }
    const bool delay_ack = compact_kcp();
    flush_delivery_ack(stream, lane_id);
    if (!stream.tx.empty() && age(stream.last_ack) >= session_timeout_ms)
      fail("delivery acknowledgement timeout");
    for (auto &item : stream.tx) {
      if (item.seq <= stream.sent_seq) continue;
      const bool use_tcp = mode == 1 || epoch == 2 ||
          (mode == 3 && item.prefer_tcp && !bulk_tcp_disabled && item.seq > stream.rescue_through &&
           tcp != no_socket && tcp_connected);
      const message data{1, epoch, item.seq, stream.recv_seq, item.data, lane_id, item.more};
      if (!(use_tcp ? send_tcp(data) : send_message(data))) break;
      if (!use_tcp && delay_ack && stream.ack_pending)
        stream.delivery_ack.on_queued_data = true;
      item.sent_tcp = use_tcp;
      stream.sent_seq = item.seq;
      stream.highest_sent = std::max(stream.highest_sent, item.seq);
    }
  }
  void step(unsigned wait_ms, bool wake_on_readable) {
    if (peer_closed && rx.empty())
      fail("transport session closed");
    if (!peer_closed) {
      pump();
      flush_tcp();
    }
    // step 的调用方接着会 read，已有数据就立即交付；raw poll 只驱动网络，
    // 适配器可能已经满了，旧 rx 不能把它唤醒成忙循环。两者都继续推进协议。
    if (wake_on_readable && !rx.empty())
      wait_ms = 0;
    fd_set reads, writes;
    FD_ZERO(&reads);
    FD_ZERO(&writes);
    socket_type highest = 0;
    const auto wake_socket =
        wakeup ? socket_type(wakeup->descriptor()) : no_socket;
    if (wakeup) {
      FD_SET(wake_socket, &reads);
      highest = wake_socket;
    }
    if (!peer_closed && tcp != no_socket) {
      FD_SET(tcp, &reads);
      if (!tcp_connected || !tcp_queue.empty())
        FD_SET(tcp, &writes);
      highest = std::max(highest, tcp);
    }
    if (!peer_closed && udp != no_socket && epoch == 1) {
      FD_SET(udp, &reads);
      highest = std::max(highest, udp);
    }
    timeval wait{};
    wait.tv_usec = decltype(wait.tv_usec)(std::min(wait_ms, 10u) * 1000);
    int count = select(int(highest) + 1, &reads, &writes, nullptr, &wait);
    if (count < 0) {
      if (blocked())
        return;
      fail("transport select failed");
    }
    if (wakeup && FD_ISSET(wake_socket, &reads))
      wakeup->consume();
    if (peer_closed)
      return; // 对端已关闭：只等应用 read 或释放的唤醒，不再读 socket 的持续 EOF。
    if (tcp != no_socket && !tcp_connected && FD_ISSET(tcp, &writes)) {
      int error = 0;
#ifdef _WIN32
      int size = sizeof(error);
#else
      socklen_t size = sizeof(error);
#endif
      if (getsockopt(tcp, SOL_SOCKET, SO_ERROR,
                     reinterpret_cast<char *>(&error), &size) ||
          error)
        fail("TCP connect failed");
      tcp_connected = true;
      if (!mode)
        ready = true;
    }
    if (tcp != no_socket && tcp_connected && FD_ISSET(tcp, &reads)) {
      std::array<uint8_t, 16384> b{};
      int n = int(
          ::recv(tcp, reinterpret_cast<char *>(b.data()), int(b.size()), 0));
      if (n == 0 || (n < 0 && !blocked()))
        lose_tcp(n == 0);
      else if (n > 0) {
        append(tcp_input, b.data(), size_t(n));
        parse_tcp();
      }
    }
    if (!peer_closed && udp != no_socket && epoch == 1 && FD_ISSET(udp, &reads))
      read_udp();
    if (!peer_closed) {
      pump();
      flush_tcp();
    }
  }
  size_t write(const uint8_t *data, size_t size) {
    if (!ready || peer_closed)
      return 0;
    if (!size)
      return 0;
    if (!mode) {
      const int count = write_socket(tcp, data, size);
      if (count < 0) {
        if (!blocked())
          lose_tcp(false);
        return 0;
      }
      return size_t(count);
    }
    // 先限制输入，再做分片算术；C ABI 的 size_t 可来自不可信调用方。
    if (size > max_buffer)
      fail("send exceeds session budget");
    size_t frames = (size + chunk_size - 1) / chunk_size,
           cost = size + frames * message_header;
    if (cost > max_buffer || frames > 4096)
      fail("send exceeds session budget");
    // 对端窗口 = 未确认块 + 已确认未读块；超过协商容量就等待（返回 0），对端缓存因此有界。
    if (tx_bytes + peer_held_bytes + cost > max_buffer ||
        tx.size() + bulk.tx.size() + peer_held.size() + bulk.peer_held.size() + frames > 4096) {
      window_wanted = !peer_held.empty();
      return 0;
    }
    window_wanted = false;
    if (std::numeric_limits<uint64_t>::max() - tx_seq < frames)
      fail("transport sequence exhausted");
    if (tx.empty())
      last_ack = clock::now();
    for (size_t offset = 0; offset < size;) {
      size_t end = std::min(offset + chunk_size, size);
      tx.push_back(sent{++tx_seq, bytes(data + offset, data + end),
                        size >= chunk_size, false, end < size});
      offset = end;
    }
    tx_bytes += cost;
    return size;
  }
  size_t read(uint8_t *data, size_t size) {
    if (rx.empty() || !size)
      return 0;
    auto &front = rx.front();
    size_t n = std::min(size, front.data.size() - rx_offset);
    std::copy_n(front.data.data() + rx_offset, n, data);
    rx_offset += n;
    if (rx_offset == front.data.size()) {
      const size_t cost = front.data.size() + (mode ? message_header : 0);
      rx_bytes -= cost;
      if (mode) {
        --rx_chunks;
        auto &stream = lane(front.lane);
        stream.consumed = front.seq;
        stream.freed_bytes += cost;
        ++stream.freed_chunks;
      }
      rx.pop_front();
      rx_offset = 0;
    }
    return n;
  }
};
stream_transport::stream_transport(const std::string &a, uint16_t p, unsigned m,
                                   const std::string &key, size_t limit,
                                   uint32_t timeout, transport_wakeup *wakeup)
    : impl(std::make_unique<state>(m, limit, timeout)) {
  impl->wakeup = wakeup;
  impl->open(a, p, key);
}
stream_transport::~stream_transport() = default;
void stream_transport::step(unsigned wait) { impl->step(wait, true); }
void stream_transport::poll(unsigned wait) { impl->step(wait, false); }
bool stream_transport::connected() const { return impl->ready; }
size_t stream_transport::write(const uint8_t *p, size_t n) {
  return impl->write(p, n);
}
size_t stream_transport::read(uint8_t *p, size_t n) { return impl->read(p, n); }
unsigned stream_transport::active_link() const {
  return impl->active ? impl->active : 1;
}
} // namespace roost::detail
