package token

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestFrameTokenShapesAndAuthentication(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	c := sample(now)
	c.FramePolicy, c.FrameDigest = "duel_v1", strings.Repeat("ab", 32)
	for _, profile := range []string{"", "session"} {
		if profile != "" {
			c.Delivery, c.Policy, c.Incarnation, c.Generation = profile, "rules_v2", "id.with.dots", 1
			c.PolicyDigest, c.BootID = strings.Repeat("12", 32), "owning.boot"
		}
		s, err := Sign(testKey, c)
		if err != nil || !strings.HasPrefix(s, "rt3.") {
			t.Fatalf("FC ticket: %q, %v", s, err)
		}
		got, err := Verify(testKey, s, c.Relay, now)
		if err != nil || got != c {
			t.Fatalf("FC %q roundtrip: %+v, %v", profile, got, err)
		}
		fields := strings.Split(s, ".")
		for i := 0; i < len(fields)-1; i++ {
			other := append([]string(nil), fields...)
			other[i] += "A"
			if _, err := Verify(testKey, strings.Join(other, "."), c.Relay, now); !errors.Is(err, ErrInvalid) {
				t.Fatalf("unsigned field %d, profile %q", i, profile)
			}
		}
	}
	for _, bad := range [][2]string{{"", c.FrameDigest}, {c.FramePolicy, ""}, {"bad.name", c.FrameDigest}, {c.FramePolicy, strings.ToUpper(c.FrameDigest)}, {c.FramePolicy, strings.Repeat("g", 64)}} {
		x := c
		x.FramePolicy, x.FrameDigest = bad[0], bad[1]
		if _, err := Sign(testKey, x); err == nil {
			t.Fatal("signed malformed FC identity", bad)
		}
	}
	for _, mutate := range []func(*Claims){func(c *Claims) { c.BootID = "" }, func(c *Claims) { c.PolicyDigest = "" }, func(c *Claims) { c.Delivery = "recoverable" }, func(c *Claims) { c.FramePolicy, c.FrameDigest = "", "" }} {
		x := c
		mutate(&x)
		if _, err := Sign(testKey, x); err == nil {
			t.Fatalf("incomplete joint context signed: %+v", x)
		}
	}
	c.BootID, c.PolicyDigest = "", ""
	c.FramePolicy, c.FrameDigest, c.Delivery = "", "", "session"
	const rt2 = "rt2.1800000030.cmVsYXktMQ.cm9vbS53aXRoLmRvdHM.YWNjOjQy.member.8.session.1.aWQud2l0aC5kb3Rz.cnVsZXNfdjI.sPN6EiCDkoOs3Sj4UHMlBnKSY3M-Uu3ga_gYoTpp_70"
	if s, err := Sign(testKey, c); err != nil || s != rt2 {
		t.Fatalf("rt2 bytes changed: %q %v", s, err)
	}
}
