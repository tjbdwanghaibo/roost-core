package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/spf13/viper"
)

func TestIngressIncompleteClassificationPreservesOrdinaryErrors(t *testing.T) {
	cause := errors.New("controller drain failed")
	cases := []struct {
		name       string
		close      IngressFunc
		incomplete bool
		wantCause  error
	}{
		{"success", func(context.Context) error { return nil }, false, nil},
		{"ordinary", func(context.Context) error { return cause }, false, cause},
		{"explicit", func(context.Context) error { return errors.Join(ErrDrainIncomplete, cause) }, true, cause},
		{"wrapped", func(context.Context) error { return fmt.Errorf("wrapped: %w", errors.Join(ErrDrainIncomplete, cause)) }, true, cause},
		{"canceled", func(context.Context) error { return context.Canceled }, true, context.Canceled},
		{"deadline", func(context.Context) error { return context.DeadlineExceeded }, true, context.DeadlineExceeded},
		{"panic", func(context.Context) error { panic("unexpected closer panic") }, true, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			complete, err := closeInputs(t.Context(), []namedIngress{{name: tc.name, closer: tc.close}})
			if complete == tc.incomplete || errors.Is(err, ErrDrainIncomplete) != tc.incomplete {
				t.Fatalf("complete=%v, err=%v", complete, err)
			}
			if tc.wantCause != nil && !errors.Is(err, tc.wantCause) {
				t.Fatalf("cause lost: %v", err)
			}
			if tc.name == "success" && err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRegisteredIngressExposesIncompleteMarker(t *testing.T) {
	registry := NewRegistry(viper.New())
	cause := errors.New("permanent drain failure")
	if err := AddIngress(registry, "controller", IngressFunc(func(context.Context) error {
		return errors.Join(ErrDrainIncomplete, cause)
	})); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		err := CloseRegisteredIngress(t.Context(), registry)
		if !errors.Is(err, ErrDrainIncomplete) || !errors.Is(err, cause) {
			t.Fatalf("repeated close lost identity: %v", err)
		}
	}
}

func TestIngressExpiredWaitKeepsContextCause(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	release := make(chan struct{})
	defer close(release)
	complete, err := closeInputs(ctx, []namedIngress{{name: "blocked", closer: IngressFunc(func(context.Context) error {
		<-release
		return nil
	})}})
	if complete || !errors.Is(err, context.Canceled) || !errors.Is(err, ErrDrainIncomplete) {
		t.Fatalf("expired wait lost classification: complete=%v err=%v", complete, err)
	}
}

type explicitIncompleteIngress struct {
	ingressStoreMod
	cause error
}

func (m *explicitIncompleteIngress) CloseIngress(context.Context) error {
	return errors.Join(ErrDrainIncomplete, m.cause)
}

func TestExplicitIncompleteIngressPreservesShutdownDependencies(t *testing.T) {
	bus := &fakeIngressBus{}
	store := &ingressStoreMod{name: "store"}
	cause := errors.New("controller could not drain")
	input := &explicitIncompleteIngress{ingressStoreMod: ingressStoreMod{name: "input"}, cause: cause}
	shutdown := false
	svc := &ingressService{bus: bus, serving: make(chan struct{}), handler: func() string { return answerOK }}
	svc.onShutdown = func() { shutdown = true }
	a := New("roost-test", "0.0.0")
	a.Mods(bus, store, input)
	a.RegisterServer("game", svc)
	err := runIngressApp(t, a, svc, func(signals chan<- os.Signal) { signals <- os.Interrupt })
	if !errors.Is(err, ErrDrainIncomplete) || !errors.Is(err, cause) {
		t.Fatalf("Execute lost drain failure: %v", err)
	}
	if shutdown || store.stopped.Load() || input.stopped.Load() || bus.stopped.Load() {
		t.Fatal("incomplete ingress shut down a dependent service or module")
	}
}

func TestIngressMarkerDoesNotChangeGlobalStopRules(t *testing.T) {
	if stopIncomplete(ErrDrainIncomplete) {
		t.Fatal("ingress-only marker changed the global Stop/Shutdown classifier")
	}
}
