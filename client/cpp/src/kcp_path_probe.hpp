#pragma once
#include "socket_io.hpp"
#include <array>
#include <chrono>
#include <vector>

namespace roost::detail {
// A candidate link carries only RM01 until READY proves the new binding.
// The existing Session remains responsible for business frames throughout.
enum class roam_role { udp_primary, tcp_primary, tcp_standby };
struct roam_exchange {
  using clock = std::chrono::steady_clock;
  using bytes = std::vector<uint8_t>;
  enum class progress { waiting, accepted, failed };
  socket_type fd = no_socket;
  roam_role role;
  uint64_t generation;
  clock::time_point expires;
  roam_exchange(roam_role path, uint64_t gen, clock::time_point first_reply, clock::time_point full_deadline)
      : role(path), generation(gen), expires(first_reply), confirmed_deadline(full_deadline) {}
  ~roam_exchange() { close_socket(fd); }
  roam_exchange(const roam_exchange &) = delete;
  roam_exchange &operator=(const roam_exchange &) = delete;
  bool start(const sockaddr_storage &addr, int addrlen, const bytes &id,
             const bytes &key);
  bool confirm_attempted() const { return sent_confirm; }
  progress poll(const bytes &key, clock::time_point now);

private:
  std::array<uint8_t, 128> outgoing{}, incoming{};
  size_t sent = 0, read = 0;
  bool connecting = false, confirmed = false, sent_confirm = false;
  clock::time_point resend_at{};
  clock::time_point confirmed_deadline;
  bool datagram() const { return role == roam_role::udp_primary; }
  void sign(const bytes &key);
};
} // namespace roost::detail
