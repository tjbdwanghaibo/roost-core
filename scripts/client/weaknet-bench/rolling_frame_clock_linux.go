//go:build linux && single_room_study && repair_measure && rolling_history && !repair_oracle

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

const rollingFrameTiming = true

type studyNSID struct{ dev, ino uint64 }

func studyNamespaceID(path string) (studyNSID, bool) {
	var st unix.Stat_t
	if unix.Stat(path, &st) != nil {
		return studyNSID{}, false
	}
	return studyNSID{uint64(st.Dev), st.Ino}, true
}

// 仅用于本场两进程对时。先核对同 boot 摘要、同 time namespace，再将各自 elapsed
// 加回原点；两个原点的标定误差需要相加，不能直接相减事件 ns 或改用墙钟。
type rollingFrameClock struct {
	Schema        string `json:"schema"`
	OriginNS      int64  `json:"origin_ns"`
	UncertaintyNS int64  `json:"uncertainty_ns"`
	TimeNamespace string `json:"time_namespace"` // nsfs dev:ino，不是 netns
	BootID        string `json:"boot_id"`        // 原始 UUID（不含换行）的 SHA-256 小写 hex
}

func readRollingFrameClock(origin, uncertainty int64) (*rollingFrameClock, error) {
	ns, ok := studyNamespaceID("/proc/self/ns/time")
	if !ok {
		return nil, errors.New("frame clock: Linux time namespace unavailable")
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return nil, errors.New("frame clock: boot identity unavailable")
	}
	return measuredRollingFrameClock(origin, uncertainty, ns, boot)
}

func measuredRollingFrameClock(origin, uncertainty int64, ns studyNSID, boot []byte) (*rollingFrameClock, error) {
	// monotonicOrigin 失败时返回 (0, 0)；也拒绝无法分辨误差的零宽采样窗。
	if origin <= 0 || uncertainty <= 0 || ns.dev == 0 || ns.ino == 0 {
		return nil, errors.New("frame clock: missing monotonic calibration or namespace identity")
	}
	// procfs 的确切格式。残缺标识不能变成看似有效、两侧恰好相同的摘要。
	if len(boot) != 37 || boot[36] != '\n' {
		return nil, errors.New("frame clock: invalid boot identity")
	}
	nonzero := false
	for i, b := range boot[:36] {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if b == '-' {
				continue
			}
		} else if b >= '0' && b <= '9' || b >= 'a' && b <= 'f' {
			nonzero = nonzero || b != '0'
			continue
		}
		return nil, errors.New("frame clock: invalid boot identity")
	}
	if !nonzero {
		return nil, errors.New("frame clock: empty boot identity")
	}
	sum := sha256.Sum256(boot[:36])
	return &rollingFrameClock{Schema: "linux_frame_clock_v1", OriginNS: origin, UncertaintyNS: uncertainty,
		TimeNamespace: fmt.Sprintf("%d:%d", ns.dev, ns.ino), BootID: hex.EncodeToString(sum[:])}, nil
}
