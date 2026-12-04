package dualconn

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"
)

// 用与老客户端相同的 RH04 Open 验证协议选择。只有签名覆盖的精确能力标记才能启用 RD05。
func TestKCPReadyNegotiatesSignedOffer(t *testing.T) {
	l, _ := testListener(t)
	for _, tc := range []struct {
		name, offer     string
		compact, tamper bool
	}{
		{name: "legacy"}, {name: "unknown", offer: "RC02"}, {name: "compact", offer: "RC01", compact: true},
		{name: "mutated-after-signing", tamper: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, err := net.DialTimeout("tcp", l.Addr().String(), time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(time.Second))
			ephemeral, err := ecdh.X25519().GenerateKey(rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			var h hello
			copy(h[:4], "RH04")
			h[4], h[5] = helloOpen, byte(TCP)
			copy(h[8:40], ephemeral.PublicKey().Bytes())
			rand.Read(h[40:56])
			binary.BigEndian.PutUint32(h[88:92], 1<<20)
			copy(h[92:96], tc.offer)
			key, err := masterKey(ephemeral, l.private.PublicKey(), h[8:40], l.private.PublicKey().Bytes(), h[40:56])
			if err != nil {
				t.Fatal(err)
			}
			h.sign(key)
			if tc.tamper {
				h.offerCompact()
			}
			if err = writeAll(conn, h[:]); err != nil {
				t.Fatal(err)
			}
			var r hello
			_, err = io.ReadFull(conn, r[:])
			if tc.tamper {
				if err != io.EOF {
					t.Fatalf("mutated offer got %v", err)
				}
				return
			}
			if err != nil || !validReply(h, r, key) || r[4] != helloReady {
				t.Fatalf("invalid Ready: %v", err)
			}
			got := binary.BigEndian.Uint32(r[92:96])
			want := uint32(l.config.FailoverTimeout / time.Millisecond)
			if tc.compact {
				want |= compactReadyBit
			}
			if got != want {
				t.Fatalf("Ready flags %#x, want %#x", got, want)
			}
			server, err := l.Accept()
			if err != nil {
				t.Fatal(err)
			}
			defer server.Close()
			if server.(*Conn).Stats().CompactKCP != tc.compact {
				t.Fatal("server used a different format than signed Ready")
			}
		})
	}
}

func TestKCPRecordFormatsStayFixedAfterNegotiation(t *testing.T) {
	for _, compact := range []bool{false, true} {
		key := make([]byte, 32)
		send, receive := newProtector(key, false), newProtector(key, true)
		send.compact, receive.compact = compact, !compact
		for _, link := range []byte{linkTCP, linkUDP} {
			packet := send.seal(link, send.encodeMessage(message{kind: msgPing, epoch: 1}))
			if _, ok := receive.open(link, packet); ok {
				t.Fatalf("compact=%t accepted format change", compact)
			}
			if receive.replay[link-1].high != 0 {
				t.Fatal("wrong wire format advanced replay state")
			}
		}
	}
}
