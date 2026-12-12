// Command dungeon-host is a local live validation host, not a public multiplayer service.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/battleasset"
	"github.com/tjbdwanghaibo/roost-core/scripts/jolt/dungeon-host/encounter"
)

func load(clipPath, scenePath string) (*arena, error) {
	cf, err := os.Open(clipPath)
	if err != nil {
		return nil, err
	}
	c, err := battleasset.Load(cf)
	err = errors.Join(err, cf.Close())
	if err != nil {
		return nil, fmt.Errorf("load clip: %w", err)
	}
	sf, err := os.Open(scenePath)
	if err != nil {
		return nil, err
	}
	s, err := encounter.LoadScene(sf)
	err = errors.Join(err, sf.Close())
	if err != nil {
		return nil, fmt.Errorf("load scene: %w", err)
	}
	return newArena(c, s)
}
func loopback(address string) (netip.AddrPort, error) {
	p, err := netip.ParseAddrPort(address)
	if err != nil || !p.Addr().IsLoopback() || p.Addr().Zone() != "" {
		return netip.AddrPort{}, fmt.Errorf("listen must be a literal loopback IP:port (e.g. 127.0.0.1:7777 or [::1]:7777)")
	}
	return p, nil
}

// serve owns the listener and arena until cancellation, a fatal step error or a socket failure.
func serve(ctx context.Context, a *arena, ln net.Listener) error {
	defer a.close()
	s := http.Server{Handler: a.handler(), ReadHeaderTimeout: 2 * time.Second, ReadTimeout: 3 * time.Second, WriteTimeout: 3 * time.Second, IdleTimeout: 15 * time.Second, MaxHeaderBytes: 8192}
	done := make(chan error, 1)
	ticker := time.NewTicker(a.step)
	defer ticker.Stop()
	go func() { done <- s.Serve(ln) }()
	var err error
running:
	for {
		select {
		case <-ctx.Done():
			break running
		case err = <-done:
			return err
		case now := <-ticker.C:
			if err = a.tick(now); err != nil {
				break running
			}
		}
	}
	stop, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if e := s.Shutdown(stop); e != nil {
		err = errors.Join(err, e, s.Close())
	}
	if e := <-done; !errors.Is(e, http.ErrServerClosed) {
		err = errors.Join(err, e)
	}
	return err
}
func command(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	f := flag.NewFlagSet("dungeon-host", flag.ContinueOnError)
	f.SetOutput(stderr)
	clip := f.String("clip", "", "exported battleasset v1 JSON (required)")
	scene := f.String("scene", "", "dragon-drill scene JSON (required)")
	addr := f.String("listen", "127.0.0.1:7777", "literal loopback IP:port")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || *clip == "" || *scene == "" {
		return fmt.Errorf("usage: dungeon-host -clip <v1.json> -scene <scene.json> [-listen 127.0.0.1:7777]")
	}
	p, err := loopback(*addr)
	if err != nil {
		return err
	}
	a, err := load(*clip, *scene)
	if err != nil {
		return fmt.Errorf("create live dungeon: %w", err)
	}
	ln, err := net.ListenTCP("tcp", net.TCPAddrFromAddrPort(p))
	if err != nil {
		a.close()
		return err
	}
	fmt.Fprintf(stdout, "dungeon-host http://%s clip=%q sourceSHA256=%s tickHz=%d (local verification)\n", ln.Addr(), a.info.Clip, a.info.Source, a.info.Hz)
	return serve(ctx, a, ln)
}
func main() {
	if len(os.Args) > 1 && os.Args[1] == "physicsroom" {
		if err := runRoomOwner(os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := command(ctx, os.Args[1:], os.Stdout, os.Stderr)
	cancel()
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
