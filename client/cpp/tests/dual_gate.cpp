#include "roost/client.hpp"
#include <chrono>
#include <iostream>
#include <fstream>
#include <iterator>
#include <stdexcept>
#include <thread>
#include <vector>

static size_t payload_size(unsigned ordinal) {
  return ordinal % 2 == 0 ? 20 * 1024 : 128;
}

int main(int argc, char **argv) {
  try {
    if (argc < 4 || argc > 6)
      throw std::runtime_error("usage: dual_gate port public_key_or_ca_file mode [tls_name [reject]]");
    const auto mode = uint32_t(std::stoul(argv[3]));
    auto options = roost_default_options();
    options.heartbeat_ms = 0;
    options.request_timeout_ms = 5000;
    roost::client client(options);
    bool ready = false;
    unsigned ready_count = 0, responses = 0, pushes = 0;
    unsigned idle_pushes = 0;
    bool closed = false;
    std::string failure;
    client.on_event = [&](const roost::client_event &e) {
      if (e.type == ROOST_CLOSED)
      {
        closed = true;
        failure.assign(e.payload.begin(), e.payload.end());
      }
      if (e.type == ROOST_READY) {
        ready = true;
        ++ready_count;
      }
      if (e.type == ROOST_PUSH) {
        if (e.id == 201 && e.kind == 1 && e.payload == std::vector<uint8_t>{1}) {
          ++idle_pushes;
          return;
        }
        if (e.id != 200 || e.kind != 1 || e.payload.size() != payload_size(pushes) ||
            e.payload[0] != pushes)
          throw std::runtime_error("duplicated or reordered Sync push");
        ++pushes;
      }
    };
    client.on_callback_error = []() {
      throw std::runtime_error("callback validation failed");
    };
    const std::string scenario = argc >= 5 ? argv[4] : "";
    const bool kcp_move = scenario == "--kcp-move";
    const bool kcp_standby = scenario == "--kcp-standby";
    const bool kcp_brief = scenario == "--kcp-brief";
    const bool kcp_slow_udp = scenario == "--kcp-slow-udp";
    const bool quic = argc >= 5 && scenario.rfind("--kcp-", 0) != 0;
    const bool reject = argc == 6;
    if (quic) {
      std::ifstream file(argv[2]);
      if (!file) throw std::runtime_error("cannot read CA PEM");
      std::string pem{std::istreambuf_iterator<char>(file), {}};
      client.connect_quic("127.0.0.1", uint16_t(std::stoi(argv[1])), "dual-test", argv[4], pem, mode);
    } else {
      client.connect_dual("127.0.0.1", uint16_t(std::stoi(argv[1])), "dual-test", mode, argv[2]);
    }
    auto until = std::chrono::steady_clock::now() + std::chrono::seconds(15);
    while (!ready) {
      client.pump();
      if (closed) {
        if (reject && failure.find("certificate") != std::string::npos) return 0;
        throw std::runtime_error("connect failed: " + failure);
      }
      if (std::chrono::steady_clock::now() > until)
        throw std::runtime_error("ready timeout");
      std::this_thread::sleep_for(std::chrono::milliseconds(1));
    }
    if (reject) throw std::runtime_error("untrusted Gate accepted");
    for (unsigned i = 0; i < 32; ++i) {
      if (i == 4 && (scenario == "--kcp-stale-standby" || scenario == "--kcp-live-standby")) {
        const auto expected_link = scenario == "--kcp-live-standby" ? ROOST_DUAL_TCP : ROOST_DUAL_UDP;
        if (client.active_link() != expected_link)
          throw std::runtime_error("ACK stall promoted an unproven TCP path or ignored a live standby");
      }
      if ((kcp_brief || kcp_slow_udp) && i == 8 && client.active_link() != ROOST_DUAL_UDP)
        throw std::runtime_error("failed to keep a responsive UDP path");
      const bool move = ((quic || kcp_move) && (i == 4 || i == 14)) ||
                        (kcp_standby && i == 4);
      if (move && client.notify_network_changed() != (mode != ROOST_DUAL_TCP))
        throw std::runtime_error("migration request rejected");
      if (kcp_standby && i == 4) {
        // Player stays idle until the new UDP generation carries a server-originated push.
        while (idle_pushes == 0) {
          client.pump();
          if (closed || std::chrono::steady_clock::now() > until)
            throw std::runtime_error("no server push after UDP migration");
          std::this_thread::sleep_for(std::chrono::milliseconds(1));
        }
      }
      std::vector<uint8_t> body(payload_size(i), uint8_t(i));
      client.request(100, 101, body, [&, i](const roost::client_event &e) {
        if (e.type != ROOST_RESPONSE ||
            e.payload != std::vector<uint8_t>(payload_size(i), uint8_t(i)))
          throw std::runtime_error("invalid response");
        ++responses;
      });
      while (responses <= i || pushes <= i) {
        client.pump();
        if (closed) throw std::runtime_error("closed: "+failure);
        if (std::chrono::steady_clock::now() > until)
          throw std::runtime_error("response or Sync timeout at "+std::to_string(i));
        std::this_thread::sleep_for(std::chrono::milliseconds(1));
      }
    }
    const unsigned expected = mode == ROOST_DUAL_UDP || scenario == "--kcp-stale-standby"
                                  ? ROOST_DUAL_UDP : ROOST_DUAL_TCP;
    if (client.active_link() != expected || ready_count != 1 || closed || idle_pushes != unsigned(kcp_standby))
      throw std::runtime_error("unexpected active link or repeated login");
    std::cout << "ready=1 responses=" << responses << " sync=" << pushes
              << " closed=0 active=" << client.active_link() << "\n";
    if (kcp_standby) std::cout << "idle_new_udp_push=" << idle_pushes << "\n";
    return 0;
  } catch (const std::exception &e) {
    std::cerr << e.what() << "\n";
    return 1;
  }
}
