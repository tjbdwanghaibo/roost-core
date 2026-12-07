#include "kcp_path_probe.hpp"
#include "../third_party/monocypher/monocypher.h"
#include <algorithm>
#include <cstring>
#ifndef _WIN32
#include <netinet/in.h>
#include <netinet/tcp.h>
#include <sys/select.h>
#endif
namespace roost::detail {
void roam_exchange::sign(const bytes &key) {
  crypto_blake2b_keyed(outgoing.data() + 96, 32, key.data(), key.size(),
                       outgoing.data(), 96);
  sent = 0;
}
bool roam_exchange::start(const sockaddr_storage &addr, int addrlen,
                          const bytes &id, const bytes &key) {
  fd = ::socket(addr.ss_family, datagram() ? SOCK_DGRAM : SOCK_STREAM, 0);
  if (fd == no_socket)
    return false;
  nonblocking(fd);
  if (!datagram()) {
    int one = 1;
    if (setsockopt(fd, IPPROTO_TCP, TCP_NODELAY,
                   reinterpret_cast<const char *>(&one), sizeof(one)))
      return false;
  }
  if (::connect(fd, reinterpret_cast<const sockaddr *>(&addr), addrlen)) {
    if (!blocked())
      return false;
    connecting = true;
  }
  std::memcpy(outgoing.data(), "RM01", 4);
  outgoing[4] = 1;
  outgoing[5] = datagram() ? 2 : 1;
  outgoing[6] = role == roam_role::tcp_standby ? 1 : 0;
  std::copy(id.begin(), id.end(), outgoing.begin() + 8);
  for (unsigned i = 0; i < 8; i++)
    outgoing[31 - i] = uint8_t(generation >> (i * 8));
  random_bytes(outgoing.data() + 32, 16);
  sign(key);
  return true;
}
roam_exchange::progress roam_exchange::poll(const bytes &key,
                                            clock::time_point now) {
  if (now >= expires || fd == no_socket)
    return progress::failed;
  if (connecting) {
    fd_set w;
    FD_ZERO(&w);
    FD_SET(fd, &w);
    timeval immediate{};
    if (select(int(fd) + 1, nullptr, &w, nullptr, &immediate) <= 0)
      return progress::waiting;
    int error = 0;
#ifdef _WIN32
    int size = sizeof(error);
#else
    socklen_t size = sizeof(error);
#endif
    if (getsockopt(fd, SOL_SOCKET, SO_ERROR, reinterpret_cast<char *>(&error),
                   &size) ||
        error)
      return progress::failed;
    connecting = false;
  }
  if (datagram() && sent == outgoing.size() && now >= resend_at)
    sent = 0;
  if (sent < outgoing.size()) {
    if (confirmed)
      sent_confirm = true;
    int n = write_socket(fd, outgoing.data() + sent, outgoing.size() - sent);
    if (n <= 0)
      return n < 0 && (blocked() || datagram()) ? progress::waiting
                                                : progress::failed;
    if (datagram() && size_t(n) != outgoing.size())
      return progress::failed;
    sent += size_t(n);
    if (sent != outgoing.size())
      return progress::waiting;
    resend_at = now + std::chrono::milliseconds(100);
  }
  if (datagram()) {
    std::array<uint8_t, 129> packet;
    int n = int(::recv(fd, reinterpret_cast<char *>(packet.data()),
                       int(packet.size()), 0));
    if (n != int(incoming.size()))
      return progress::waiting;
    std::copy_n(packet.begin(), incoming.size(), incoming.begin());
  } else {
    int n = int(::recv(fd, reinterpret_cast<char *>(incoming.data() + read),
                       int(incoming.size() - read), 0));
    if (n <= 0)
      return n < 0 && blocked() ? progress::waiting : progress::failed;
    read += size_t(n);
    if (read != incoming.size())
      return progress::waiting;
    read = 0;
  }
  std::array<uint8_t, 32> mac;
  crypto_blake2b_keyed(mac.data(), 32, key.data(), key.size(), incoming.data(),
                       96);
  if (crypto_verify32(mac.data(), incoming.data() + 96) ||
      std::memcmp(incoming.data(), "RM01", 4) ||
      std::memcmp(outgoing.data() + 5, incoming.data() + 5, 43) ||
      !std::all_of(incoming.begin() + 64, incoming.begin() + 96,
                   [](uint8_t b) { return b == 0; }))
    return datagram() ? progress::waiting : progress::failed;
  if (incoming[4] == 2 && !confirmed) {
    std::copy_n(incoming.begin() + 48, 16, outgoing.begin() + 48);
    outgoing[4] = 3;
    confirmed = true;
    expires = confirmed_deadline;
    sign(key);
    return progress::waiting;
  }
  if (incoming[4] == 4 && confirmed &&
      std::equal(incoming.begin() + 48, incoming.begin() + 64,
                 outgoing.begin() + 48))
    return progress::accepted;
  return datagram() ? progress::waiting : progress::failed;
}
} // namespace roost::detail
