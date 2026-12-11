package fpsroute

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/service/fpsroom/managed"
)

func TestPermissionsArePairedAndLiteral(t *testing.T) {
	g := Peer{Game, gateway.ProcessIdentity{ServerID: 1, Incarnation: strings.Repeat("a", 16)}}
	gt := Peer{Gate, gateway.ProcessIdentity{ServerID: 2, Incarnation: strings.Repeat("b", 16)}}
	o := Peer{FPS, gateway.ProcessIdentity{ServerID: 3, Incarnation: strings.Repeat("c", 16)}}
	configs := []Config{{Namespace: "rooms.prod", Local: g, Peers: []Peer{gt, o}}, {Namespace: "rooms.prod", Local: gt, Peers: []Peer{g, o}}, {Namespace: "rooms.prod", Local: o, Peers: []Peer{gt, g}}}
	publisher := map[string]Peer{}
	subscriber := map[string]Peer{}
	for _, c := range configs {
		pub, sub, err := Permissions(c)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range pub {
			if _, ok := publisher[s]; ok || strings.ContainsAny(s, "*> ") {
				t.Fatal(s)
			}
			publisher[s] = c.Local
		}
		for _, s := range sub {
			if _, ok := subscriber[s]; ok {
				t.Fatal(s)
			}
			subscriber[s] = c.Local
		}
	}
	for s, src := range publisher {
		dst, ok := subscriber[s]
		if !ok || src == dst || !strings.Contains(s, ".from."+token(src)+".") {
			t.Fatal(s)
		}
	}
	if len(subscriber) != len(publisher) {
		t.Fatal("asymmetric ACL")
	}
	bad := configs[2]
	bad.Peers = slices.Clone(bad.Peers)
	second := g
	second.Process.Incarnation = strings.Repeat("d", 16)
	bad.Peers = append(bad.Peers, second)
	if _, _, err := Permissions(bad); !errors.Is(err, ErrConfig) {
		t.Fatal("owner admitted multiple unpartitioned Game controllers")
	}
	bad = configs[0]
	bad.Namespace = "cutover.>"
	if _, _, err := Permissions(bad); err == nil {
		t.Fatal("wildcard namespace")
	}
	cat, err := sessroute.Freeze(sessroute.DefaultIDs(), 16384)
	if err != nil {
		t.Fatal(err)
	}
	n := Node{cfg: Config{Catalog: cat}, known: map[Peer]bool{g: true, gt: true, o: true}}
	b := gateway.Binding{Game: g.Process, Gate: gt.Process, PlayerID: 17, SessionID: "sid", ConnectionNonce: strings.Repeat("a", 32), BindID: strings.Repeat("b", 32)}
	for _, shots := range []bool{false, true} {
		grant := managed.Grant{Instance: o.Process.Incarnation, GrantID: "never-reused", AdmissionID: "different-external-id", Group: sessroute.Group, Profile: cat.Profile(), Ref: managed.Ref{ID: "run", Epoch: 5}, Binding: b, Seat: 7, Version: 45, UntilUnixMilli: 12345678, Shots: shots}
		back, e := n.managedGrant(n.routeGrant(grant, o.Process))
		if e != nil || back != grant {
			t.Fatal("lossy conversion", e)
		}
	}
}
func TestWireBounds(t *testing.T) {
	src := packet{op: push, id: 1, until: 42, meta: []byte(`{}`), body: []byte{0, 128, 255}}
	raw := src.encode()
	p, ok := unpack(raw, len(raw))
	if !ok || p.id != src.id || !bytes.Equal(src.body, p.body) || !bytes.Equal(src.meta, p.meta) {
		t.Fatal("roundtrip")
	}
	for _, b := range [][]byte{raw[:4], nil, append(bytes.Clone(raw[:19]), 255, 255, 255, 255)} {
		if _, ok := unpack(b, 1<<20); ok {
			t.Fatal("malformed packet")
		}
	}
	if _, ok := unpack(raw, len(raw)-1); ok {
		t.Fatal("oversize")
	}
}
