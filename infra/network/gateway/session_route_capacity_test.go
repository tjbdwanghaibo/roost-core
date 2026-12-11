package gateway

import (
	"errors"
	"testing"
)

func TestFPSCapacityChecksActualHalfAndQuarterPools(t *testing.T) {
	c := DefaultConfig()
	tcp := DefaultTCPConfig()
	const b = 256 << 10
	if err := checkFPSLimits(c, tcp, 100, b); !errors.Is(err, ErrAdmissionFull) {
		t.Fatalf("RS envelope rounding was ignored: %v", err)
	}
	tcp.MaxPayloadBytes += 128
	if err := checkFPSLimits(c, tcp, 100, b); err != nil {
		t.Fatal(err)
	}
	if err := checkFPSLimits(c, tcp, 200, b); !errors.Is(err, ErrAdmissionFull) {
		t.Fatal("forward pool overcommit", err)
	}
	c.ForwardWorkers = 400
	c.Outbound.ResidentBytes = 4 * 200 * 262167
	if err := checkFPSLimits(c, tcp, 200, b); err != nil {
		t.Fatal(err)
	}
	c.Outbound.ResidentBytes--
	if err := checkFPSLimits(c, tcp, 200, b); !errors.Is(err, ErrAdmissionFull) {
		t.Fatal("two maximum frames per granted seat must fit", err)
	}
}
