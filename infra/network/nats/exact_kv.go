package nats

import "context"

// ExactLogKVProvider 为不能接受自动修改存量桶策略的持久化使用方提供单独入口。
// 成功表示已读取并核对实际流的保留、容量与复制配置；不支持的实现不可回退到 KeyValue。
type ExactLogKVProvider interface {
	ExactKeyValue(context.Context, LogKVConfig) (LogKV, error)
}
