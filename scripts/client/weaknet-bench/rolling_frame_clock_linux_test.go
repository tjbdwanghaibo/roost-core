//go:build linux && single_room_study && repair_measure && rolling_history && !repair_oracle

package main

import (
	"encoding/json"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestRollingFrameClockEvidence(t *testing.T) {
	boot := []byte("12345678-1234-4234-8abc-123456789abc\n") // 合成 UUID，不是运行主机身份。
	ns := studyNSID{4, 4026531834}
	const origin = 1<<53 + 1
	clock, err := measuredRollingFrameClock(origin, 83, ns, boot)
	if err != nil {
		t.Fatal(err)
	}
	r := &serverRecorder{}
	fields := reportFields(t, r.snapshotWithClock(nil, clock))
	var read map[string]json.RawMessage
	if err := json.Unmarshal(fields["frame_clock"], &read); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"schema": `"linux_frame_clock_v1"`, "origin_ns": "9007199254740993", "uncertainty_ns": "83",
		"time_namespace": `"4:4026531834"`, "boot_id": `"f9380de2bd758ed3fea40106f2f685a8d7a6c3615b1eac5c314d67fc5dfda56b"`,
	}
	if len(read) != len(want) || fields["Diagnostic"] != nil {
		t.Fatal("unexpected evidence or full diagnostics")
	}
	for key, value := range want {
		if string(read[key]) != value {
			t.Fatalf("incorrect %s in terminal evidence", key)
		}
	}
	if reportFields(t, r.snapshot(nil))["frame_clock"] != nil {
		t.Fatal("live report mistaken for terminal evidence")
	}
	for _, bad := range []struct {
		origin, uncertainty int64
		ns                  studyNSID
		boot                []byte
	}{
		{0, 0, ns, boot}, {origin, -1, ns, boot}, {origin, 0, ns, boot}, {origin, 1, studyNSID{}, boot},
		{origin, 1, studyNSID{4, 0}, boot}, {origin, 1, ns, nil}, {origin, 1, ns, boot[:36]},
		{origin, 1, ns, []byte("12345678-1234-4234-8abc-123456789abg\n")},
		{origin, 1, ns, []byte("00000000-0000-0000-0000-000000000000\n")},
	} {
		if got, err := measuredRollingFrameClock(bad.origin, bad.uncertainty, bad.ns, bad.boot); got != nil || err == nil {
			t.Fatal("published a clock despite missing evidence")
		}
	}
}

func TestRollingFrameClockFitsKernelBracket(t *testing.T) {
	// 独立 CLOCK_MONOTONIC 夹住 time.Now()；Unix 墙钟或 elapsed 假原点不可能通过。
	var before, after unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &before); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &after); err != nil {
		t.Fatal(err)
	}
	clock, err := readRollingFrameClock(monotonicOrigin(start))
	if err != nil {
		t.Fatal(err)
	}
	if clock.OriginNS+clock.UncertaintyNS < before.Nano() || clock.OriginNS-clock.UncertaintyNS > after.Nano() {
		t.Fatal("calibrated start is outside the monotonic clock bracket")
	}
}
