//go:build !linux || !single_room_study || !repair_measure || !rolling_history || repair_oracle

package main

// 编译期关闭：旧构建不执行新的时钟调用、不记录提交事件、不追加任何 JSON 字段。
const rollingFrameTiming = false

type rollingFrameClock struct{}

func readRollingFrameClock(int64, int64) (*rollingFrameClock, error) { return nil, nil }
