// Stock KCP endpoints with memory outputs and a deterministic clock. No sockets.
#include <cstdint>
#include "../third_party/kcp/ikcp.h"
#include <memory>
#include <stdexcept>
#include <vector>

namespace {
using packet = std::vector<uint8_t>;
void check(bool ok, const char *reason) { if (!ok) throw std::runtime_error(reason); }
struct endpoint {
  std::vector<packet> wire;
  std::unique_ptr<ikcpcb, decltype(&ikcp_release)> pcb{ikcp_create(17, this), ikcp_release};
  endpoint() {
    check(bool(pcb), "KCP allocation");
    ikcp_setoutput(pcb.get(), [](const char *p, int n, ikcpcb *, void *ctx) {
      auto &e = *static_cast<endpoint *>(ctx);
      e.wire.emplace_back(p, p+n);
      return 0;
    });
    ikcp_nodelay(pcb.get(), 1, 10, 2, 0);
    ikcp_update(pcb.get(), 100);
    pcb->cwnd = 8; // Model an established lane while keeping congestion control enabled.
  }
  void send(char value) {
    check(ikcp_send(pcb.get(), &value, 1) >= 0, "KCP queue");
    ikcp_flush(pcb.get());
  }
  void input(const packet &p) {
    check(ikcp_input(pcb.get(), reinterpret_cast<const char *>(p.data()), long(p.size())) == 0, "KCP input");
  }
};
}

void test_stock_kcp() {
  // Input only queues ACKs. The scheduled Update can mix pending ACKs and new DATA.
  endpoint a, b;
  a.send('a'); a.send('b'); a.send('c');
  check(a.wire.size() == 3, "expected three original PUSHes");
  for (const auto &p : a.wire) b.input(p);
  check(b.wire.empty() && b.pcb->ackcount == 3, "input emitted early ACKs");
  check(ikcp_send(b.pcb.get(), "r", 1) >= 0, "queue return DATA");
  ikcp_update(b.pcb.get(), 109);
  check(b.wire.empty(), "flush before normal interval");
  ikcp_update(b.pcb.get(), 110);
  check(b.wire.size() == 1 && b.wire[0].size() == 3*24+25 && b.wire[0][3*24+4] == 81,
        "ordinary flush must carry pending ACKs and DATA");
  for (unsigned i = 0; i < 3; ++i) {
    const auto *seg = b.wire.front().data() + 24*i;
    check(seg[4] == 82 && seg[12] == i, "ordinary flush lost or reordered a pending KCP ACK");
  }
  a.input(b.wire[0]);
  check(ikcp_waitsnd(a.pcb.get()) == 0, "ordinary acknowledgements did not clear send window");

  // A gap and two independent ACKs must still activate upstream fast retransmit,
  // before the missing segment's RTO. Neither wall-clock sleeps nor extra copies.
  endpoint tx, rx;
  tx.send('0'); tx.send('1'); tx.send('2');
  check(tx.wire.size() == 3, "original send count");
  auto *head = iqueue_entry(tx.pcb->snd_buf.next, struct IKCPSEG, node);
  const auto rto_at = head->resendts;
  for (size_t i=1; i<=2; ++i) {
    rx.input(tx.wire[i]); // hold SN 0, only deliver SN 1 and 2
    check(rx.wire.size() == i-1, "input bypassed normal KCP update");
    ikcp_update(rx.pcb.get(), 100 + IUINT32(i)*10);
    check(rx.wire.size() == i, "ordinary ACK tick");
    tx.input(rx.wire.back());
  }
  check(head->fastack >= 2 && rto_at > 130, "missing fast retransmit evidence");
  ikcp_update(tx.pcb.get(), 130);
  check(tx.wire.size() == 4 && head->xmit == 2 && tx.wire.back()[4] == 81 &&
        tx.wire.back().back() == '0', "stock fast retransmit did not recover the gap");
  rx.input(tx.wire.back());
  for (char expected : {'0','1','2'}) {
    char value = 0;
    check(ikcp_recv(rx.pcb.get(), &value, 1) == 1 && value == expected, "reliable order after retransmit");
  }

  // No peer ACK: only a normal update at the native RTO may repeat this PUSH.
  endpoint lost, sink;
  lost.send('x');
  check(lost.wire.size() == 1, "unexpected proactive copy");
  auto *first = iqueue_entry(lost.pcb->snd_buf.next, struct IKCPSEG, node);
  const auto due = first->resendts;
  for (IUINT32 t = 110; t < due; t += 10) ikcp_update(lost.pcb.get(), t);
  check(first->fastack == 0 && first->xmit == 1 && lost.wire.size() == 1,
        "retransmission before RTO without peer ACK");
  ikcp_update(lost.pcb.get(), due);
  check(first->xmit == 2 && lost.wire.size() == 2, "missing stock RTO retransmission");
  sink.input(lost.wire.back());
  char recovered = 0;
  check(ikcp_recv(sink.pcb.get(), &recovered, 1) == 1 && recovered == 'x',
        "RTO did not deliver the missing DATA");
}
