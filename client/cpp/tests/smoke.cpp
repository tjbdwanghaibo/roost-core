#include "../src/auth_payload.hpp"
#include "roost/client.hpp"
#include "roost/network_time.hpp"
#include "roost/sync.hpp"
#include <chrono>
#include <fstream>
#include <iostream>
#include <iterator>
#include <type_traits>

// Published TCP entry: bindings use both the exact member pointer type and auto.
using tcp_connect = void (roost::client::*)(const std::string &, uint16_t,
                                           const std::string &);
static_assert(std::is_same<decltype(&roost::client::connect), tcp_connect>::value,
              "keep the original, unambiguous TCP member function");

int main(int argc, char **argv) {
  try {
    if (argc < 2)
      return 2;
    if (std::string(argv[1]) == "sync") {
      std::ifstream input(argv[2], std::ios::binary);
      roost::bytes data{std::istreambuf_iterator<char>(input), {}};
      roost::sync_receiver receiver;
      std::vector<roost::change> changes;
      if (!receiver.receive(data.data(), data.size(), changes) ||
          changes.empty() || changes[0].kind != roost::change_kind::full)
        throw std::runtime_error("full missing");
      if (receiver.receive(data.data(), data.size(), changes))
        throw std::runtime_error("duplicate applied");
      auto corrupt = data;
      corrupt[6]++; // tick 3 -> 4: not a duplicate, so the body is read
      corrupt.pop_back();
      try {
        receiver.receive(corrupt.data(), corrupt.size(), changes);
        throw std::logic_error("truncated accepted");
      } catch (const std::runtime_error &) {
      }
      receiver.reset();
      if (!receiver.receive(data.data(), data.size(), changes))
        throw std::runtime_error("reset failed");
      // The Go golden is epoch 2, tick 3, object 1/2 holding subject version
      // 3 (frame protocol 2, subject envelope v3). A delta frame (tick 4 on
      // tick 3) updates that object with an envelope that names no subject:
      // base 3, step 1, the payload; the identity comes from the baseline.
      roost::bytes delta = {0x52, 0x46, 2, 2, 1, 2, 4, 1, 1, 1,
                            2,    1,    2, 1, 1, 1, 1, 5, 0, 3,
                            1,    8,    43};
      if (!receiver.receive(delta.data(), delta.size(), changes) ||
          changes.size() != 1 || changes[0].kind != roost::change_kind::delta ||
          changes[0].update.id != 9007199254740993LL ||
          changes[0].update.name != "avatar" ||
          changes[0].update.profile != "owner" ||
          changes[0].update.version != 4)
        throw std::runtime_error("delta missing or identity not inherited");
      // A delta on a stale subject version (base 3 again, at tick 5) is a gap.
      roost::bytes stale = {0x52, 0x46, 2, 2, 1, 2, 5, 1, 1, 1,
                            2,    1,    2, 1, 1, 1, 1, 5, 0, 3,
                            1,    8,    44};
      try {
        receiver.receive(stale.data(), stale.size(), changes);
        throw std::logic_error("subject gap accepted");
      } catch (const std::runtime_error &) {
      }
      receiver.reset();
      receiver.receive(data.data(), data.size(), changes);
      receiver.receive(delta.data(), delta.size(), changes);
      roost::bytes remove = {0x52, 0x46, 2, 2, 1, 2, 5, 1, 1, 1, 3, 1, 2};
      if (!receiver.receive(remove.data(), remove.size(), changes) ||
          changes.size() != 1 || changes[0].kind != roost::change_kind::remove)
        throw std::runtime_error("remove missing");
      receiver.reset();
      receiver.receive(data.data(), data.size(), changes);
      roost::bytes empty = {0x52, 0x46, 2, 1, 1, 2, 4, 1, 0};
      receiver.receive(empty.data(), empty.size(), changes);
      if (changes.size() != 1 || !changes[0].snapshot_replacement)
        throw std::runtime_error("full replacement removal missing");
      std::cout << "PASS native Sync Go "
                   "golden/full/delta/remove/duplicate/malformed/reset\n";
      return 0;
    }
    if (std::string(argv[1]) == "auth" && argc == 4) {
      // Go 金样 auth_generation：同一票据与代号写出的信封逐字节等于 Go 的载荷（argv[2] 为 hex，argv[3] 为十进制代号）。
      const std::string want = argv[2];
      const uint64_t generation = std::stoull(argv[3]);
      const uint8_t ticket[] = {'t', 'i', 'c', 'k', 'e', 't'};
      std::vector<uint8_t> payload;
      if (!roost_detail::encode_auth(ticket, sizeof(ticket), generation, payload))
        throw std::runtime_error("auth envelope refused");
      static const char digits[] = "0123456789abcdef";
      std::string got;
      for (uint8_t b : payload) {
        got += digits[b >> 4];
        got += digits[b & 15];
      }
      if (got != want)
        throw std::runtime_error("Go/C++ auth envelope " + got + " != " + want);
      const uint8_t nul[] = {0, 't'};
      std::vector<uint8_t> unchanged{1};
      if (roost_detail::encode_auth(nul, sizeof(nul), 1, unchanged) ||
          roost_detail::encode_auth(ticket, 0, 1, unchanged) ||
          roost_detail::encode_auth(ticket, sizeof(ticket), 0, unchanged) ||
          unchanged != std::vector<uint8_t>{1})
        throw std::runtime_error("invalid auth envelope accepted");
      std::cout << "PASS native auth envelope Go golden\n";
      return 0;
    }
    if (std::string(argv[1]) == "reconnect" && argc == 3) {
      // 同一进程先后两次连接（C ABI connect → READY → 再 connect）：对端 run.py 核对两次鉴权首包的连接代号递增。
      auto *c = roost_create(roost_default_options());
      if (!c)
        throw std::runtime_error("create failed");
      const uint8_t ticket[] = {'t', 'i', 'c', 'k', 'e', 't'};
      for (int round = 0; round < 2; ++round) {
        if (!roost_connect(c, "127.0.0.1", uint16_t(std::stoi(argv[2])), ticket,
                           sizeof(ticket))) {
          roost_destroy(c);
          throw std::runtime_error("connect refused");
        }
        bool ready = false;
        auto until = std::chrono::steady_clock::now() + std::chrono::seconds(5);
        while (!ready && std::chrono::steady_clock::now() < until) {
          roost_event event{};
          while (roost_poll(c, &event))
            if (event.type == ROOST_READY)
              ready = true;
            else if (event.type == ROOST_CLOSED) {
              roost_destroy(c);
              throw std::runtime_error("closed before ready");
            }
          std::this_thread::sleep_for(std::chrono::milliseconds(1));
        }
        if (!ready) {
          roost_destroy(c);
          throw std::runtime_error("not ready");
        }
      }
      roost_destroy(c);
      std::cout << "PASS native reconnect\n";
      return 0;
    }
    auto options = roost_default_options();
    options.request_timeout_ms = 1000;
    options.heartbeat_ms = 20;
    options.max_requests = 2;
    roost::client client(options);
    bool ready = false, response = false, timeout = false, push = false;
    bool notified = false, canceled = false, second_phase = false;
    uint32_t cancel_sequence = 0;
    uint32_t seq = 0;
    bool clock_requested = false, clock_received = false;
    client.on_event = [&](const roost::client_event &e) {
      if (e.type == ROOST_READY)
        ready = true;
      if (e.type == ROOST_PUSH) {
        push = true;
        if (e.id == 10 && !client.cancel(cancel_sequence))
          throw std::runtime_error("cancel admission failed");
      }
      if (e.type == ROOST_CLOSED)
        throw std::runtime_error("unexpected close");
    };
    bool failed = false;
    client.on_callback_error = [&] { failed = true; };
    auto connect_tcp = &roost::client::connect;
    (client.*connect_tcp)("127.0.0.1", uint16_t(std::stoi(argv[1])), "ticket");
    auto until = std::chrono::steady_clock::now() + std::chrono::seconds(5);
    while (std::chrono::steady_clock::now() < until) {
      client.pump();
      if (failed)
        throw std::runtime_error("callback failed");
      if (ready && !seq) {
        seq = client.request(42, 43, {8, 1}, [&](const roost::client_event &e) {
          response =
              e.type == ROOST_RESPONSE && e.payload == roost::bytes({8, 2});
        });
        client.request(
            44, 45, {},
            [&](const roost::client_event &e) {
              timeout = e.type == ROOST_REQUEST_FAILED &&
                        e.status == ROOST_TIMEOUT_UNKNOWN;
            },
            100);
        try {
          client.request(44, 45, {}, {});
          throw std::logic_error("unbounded requests");
        } catch (const std::runtime_error &) {
        }
      }
      if (response && timeout && push && !second_phase) {
        second_phase = true;
        client.notify(50001, 2, {0xc8, 1, 3, 1},
                      [&](const roost::client_event &e) {
                        notified = e.type == ROOST_SENT && e.kind == 2;
                      });
        cancel_sequence =
            client.request(46, 47, {}, [&](const roost::client_event &e) {
              canceled = e.type == ROOST_REQUEST_FAILED &&
                         e.status == ROOST_CANCELED_UNKNOWN;
            });
      }
      if (notified && canceled && !clock_requested) {
        clock_requested = true;
        double sent = roost::local_seconds();
        client.clock_probe([&, sent](const roost::client_event &e) {
          if (e.type != ROOST_RESPONSE)
            throw std::runtime_error("clock failed");
          auto sample = roost::clock_sample::decode(
              sent, roost::local_seconds(), e.payload.data(), e.payload.size());
          roost::network_clock clock;
          clock_received = clock.observe(sample);
        });
      }
      if (clock_received) {
        client.disconnect();
        client.pump();
        std::cout << "PASS native TCP/auth/PB/push/heartbeat/timeout/bounded "
                     "requests\n";
        return 0;
      }
      std::this_thread::sleep_for(std::chrono::milliseconds(1));
    }
    throw std::runtime_error("network test deadline");
  } catch (const std::exception &e) {
    std::cerr << e.what() << "\n";
    return 1;
  }
}
