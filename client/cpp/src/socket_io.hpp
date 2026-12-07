#pragma once
#include <cstddef>
#include <cstdint>
#ifdef _WIN32
#include <winsock2.h>
#else
#include <sys/socket.h>
#endif

namespace roost::detail {
#ifdef _WIN32
using socket_type = SOCKET;
constexpr socket_type no_socket = INVALID_SOCKET;
#else
using socket_type = int;
constexpr socket_type no_socket = -1;
#endif
[[noreturn]] void fail(const char *reason);
void close_socket(socket_type fd);
bool blocked();
void nonblocking(socket_type fd);
void random_bytes(uint8_t *out, size_t count);
int write_socket(socket_type fd, const uint8_t *data, size_t size);
} // namespace roost::detail
