package driver

import (
	"errors"
	"testing"

	gonats "github.com/nats-io/nats.go"
	fnats "github.com/tjbdwanghaibo/roost-core/infra/network/nats"
)

// 有界订阅（SubscribeBounded）的异步错误经 nats.go 的 ErrorHandler 交给该订阅的 OnError。慢消费者
// （nats.go 因待处理上限丢了消息）同时满足 errors.Is(err, fnats.ErrSubscriptionDropped) 与
// errors.Is(err, nats.ErrSlowConsumer)；其他错误原样交付、不标成丢弃；不是有界订阅的错误不回调；
// OnError 里的 panic 被隔离。不需要真实的 NATS：直接调驱动装进 nats.go 的错误回调。
func TestBoundedSubscriptionSlowConsumerKeepsTheDriverError(t *testing.T) {
	state := &natsLifecycleState{}
	asyncError := applyOptions(t, buildNatsOptions(fnats.DefaultConfig(initialTestURL), state, ClientOptions{})).AsyncErrorCB
	if asyncError == nil {
		t.Fatal("the driver installed no async error handler")
	}
	owned, stranger := &gonats.Subscription{Subject: "bounded"}, &gonats.Subscription{Subject: "plain"}
	var got []error
	state.raw = map[*gonats.Subscription]*rawSubscription{owned: {onError: func(err error) { got = append(got, err) }}}

	asyncError(nil, owned, gonats.ErrSlowConsumer)
	other := errors.New("nats: permissions violation for subscription")
	asyncError(nil, owned, other)
	asyncError(nil, stranger, gonats.ErrSlowConsumer)
	if len(got) != 2 {
		t.Fatalf("OnError called %d times, want 2 (only the bounded subscription's errors): %v", len(got), got)
	}
	if !errors.Is(got[0], fnats.ErrSubscriptionDropped) || !errors.Is(got[0], gonats.ErrSlowConsumer) {
		t.Fatalf("slow consumer reported as %v; want both fnats.ErrSubscriptionDropped and nats.ErrSlowConsumer", got[0])
	}
	if got[1] != other || errors.Is(got[1], fnats.ErrSubscriptionDropped) {
		t.Fatalf("another async error reported as %v; want it unchanged and not marked dropped", got[1])
	}

	state.raw[owned].onError = func(error) { panic("observer bug") }
	asyncError(nil, owned, gonats.ErrSlowConsumer) // 不能把 panic 带进 nats.go 的回调 goroutine
}
