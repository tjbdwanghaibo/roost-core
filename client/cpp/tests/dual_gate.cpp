#include "roost/client.hpp"
#include <chrono>
#include <iostream>
#include <stdexcept>
#include <thread>
#include <vector>

static size_t payload_size(unsigned ordinal) {
  return ordinal % 2 == 0 ? 20 * 1024 : 128;
}

int main(int argc, char **argv) {
  try {
    if (argc != 4)
      throw std::runtime_error("usage: dual_gate port public_key mode");
    const auto mode = uint32_t(std::stoul(argv[3]));
    auto options = roost_default_options();
    options.heartbeat_ms = 0;
    options.request_timeout_ms = 5000;
    roost::client client(options);
    bool ready = false;
    unsigned ready_count = 0, responses = 0, pushes = 0;
    client.on_event = [&](const roost::client_event &e) {
      if (e.type == ROOST_CLOSED)
        throw std::runtime_error("business disconnect during takeover");
      if (e.type == ROOST_READY) {
        ready = true;
        ++ready_count;
      }
      if (e.type == ROOST_PUSH) {
        if (e.id != 200 || e.kind != 1 || e.payload.size() != payload_size(pushes) ||
            e.payload[0] != pushes)
          throw std::runtime_error("duplicated or reordered Sync push");
        ++pushes;
      }
    };
    client.on_callback_error = []() {
      throw std::runtime_error("callback validation failed");
    };
    client.connect("127.0.0.1", uint16_t(std::stoi(argv[1])), "dual-test", mode,
                   argv[2]);
    auto until = std::chrono::steady_clock::now() + std::chrono::seconds(15);
    while (!ready) {
      client.pump();
      if (std::chrono::steady_clock::now() > until)
        throw std::runtime_error("ready timeout");
      std::this_thread::sleep_for(std::chrono::milliseconds(1));
    }
    for (unsigned i = 0; i < 32; ++i) {
      std::vector<uint8_t> body(payload_size(i), uint8_t(i));
      client.request(100, 101, body, [&, i](const roost::client_event &e) {
        if (e.type != ROOST_RESPONSE ||
            e.payload != std::vector<uint8_t>(payload_size(i), uint8_t(i)))
          throw std::runtime_error("invalid response");
        ++responses;
      });
      while (responses <= i || pushes <= i) {
        client.pump();
        if (std::chrono::steady_clock::now() > until)
          throw std::runtime_error("response or Sync timeout");
        std::this_thread::sleep_for(std::chrono::milliseconds(1));
      }
    }
    unsigned expected = mode == 2 ? 2 : 1;
    if (client.active_link() != expected || ready_count != 1)
      throw std::runtime_error("unexpected active link or repeated login");
    std::cout << "ready=1 responses=" << responses << " sync=" << pushes
              << " closed=0 active=" << client.active_link() << "\n";
    return 0;
  } catch (const std::exception &e) {
    std::cerr << e.what() << "\n";
    return 1;
  }
}
