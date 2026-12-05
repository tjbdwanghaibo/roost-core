package token

import (
	"encoding/base64"
	"errors"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestLegacyTokenBytesAndDeliveryClaims(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	c := sample(now)
	got, err := Sign(testKey, c)
	const legacy = "rt1.1800000030.cmVsYXktMQ.cm9vbS53aXRoLmRvdHM.YWNjOjQy.member.8.UFIjh9PQJoHrkGino6etwNlt1S707x9wRLWDSiVS1v4"
	if err != nil || got != legacy {
		t.Fatalf("rt1 = %q, %v", got, err)
	}
	for _, profile := range []string{"session", "recoverable"} {
		c.Generation, c.Incarnation, c.Policy, c.Delivery = 1, "id.with.dots", "rules_v2", profile
		if profile == "recoverable" {
			c.Generation = math.MaxUint64
		}
		got, err = Sign(testKey, c)
		if err != nil || !strings.HasPrefix(got, "rt2.") {
			t.Fatalf("rt2 = %q, %v", got, err)
		}
		decoded, err := Verify(testKey, got, c.Relay, now)
		if err != nil || decoded != c {
			t.Fatalf("claims %+v, %v; want %+v", decoded, err, c)
		}
		for n, replacement := range map[int]string{0: "rt1", 7: "changed", 8: "7", 9: encode("different-id"), 10: encode("different-policy")} {
			parts := strings.Split(got, ".")
			parts[n] = replacement
			if _, err := Verify(testKey, strings.Join(parts, "."), c.Relay, now); !errors.Is(err, ErrInvalid) {
				t.Errorf("accepted tampering with field %d", n)
			}
		}
		for _, gen := range []string{"0", "0" + strconv.FormatUint(c.Generation, 10), "+1", "18446744073709551616"} {
			parts := strings.Split(got, ".")
			parts[8] = gen
			body := strings.Join(parts[:len(parts)-1], ".")
			signed := body + "." + base64.RawURLEncoding.EncodeToString(mac(testKey, body))
			if _, err := Verify(testKey, signed, c.Relay, now); !errors.Is(err, ErrInvalid) {
				t.Errorf("accepted noncanonical generation %s", gen)
			}
		}
	}
	for _, breakIt := range []func(*Claims){func(c *Claims) { c.Generation = 0 }, func(c *Claims) { c.Incarnation = "" }, func(c *Claims) { c.Delivery = "" }, func(c *Claims) { c.Policy = "" }, func(c *Claims) { c.Delivery = "client_admin" }} {
		x := c
		breakIt(&x)
		if _, err := Sign(testKey, x); err == nil {
			t.Errorf("signed incomplete delivery context: %+v", x)
		}
	}
}
