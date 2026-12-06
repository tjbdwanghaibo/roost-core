#include "socket_io.hpp"
#include <algorithm>
#include <limits>
#include <stdexcept>
#ifdef _WIN32
#include <bcrypt.h>
#else
#include <cerrno>
#include <fcntl.h>
#include <unistd.h>
#endif

namespace roost::detail {
#ifdef _WIN32
void close_socket(socket_type s) {
  if (s != no_socket)
    closesocket(s);
}
bool blocked() {
  int e = WSAGetLastError();
  return e == WSAEWOULDBLOCK || e == WSAEINPROGRESS || e == WSAEINTR;
}
#else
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
} // namespace roost::detail
