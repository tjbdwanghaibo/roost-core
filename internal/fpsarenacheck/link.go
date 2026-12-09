package fpsarenacheck

import (
	"context"
	"io"
	"net"
	"sync"
	"time"
)

// Single-use loopback link for seat 1. Only server→client bytes are paced. This is not a
// packet-loss model (TCP, congestion control and segment headers are not simulated).
func limitedDownlink(ctx context.Context, target string, kib int) (string, func(), error) {
	ln, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		return "", nil, e
	}
	life, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		client, e := ln.Accept()
		if e != nil {
			return
		}
		defer client.Close()
		server, e := (&net.Dialer{}).DialContext(life, "tcp", target)
		if e != nil {
			return
		}
		defer server.Close()
		stop := context.AfterFunc(life, func() { client.Close(); server.Close() })
		defer stop()
		up := make(chan struct{})
		go func() { defer close(up); io.Copy(server, client); server.Close() }()
		var block [1024]byte
		for {
			n, err := server.Read(block[:])
			if n > 0 {
				timer := time.NewTimer(time.Second * time.Duration(n) / time.Duration(kib*1024))
				select {
				case <-life.Done():
					timer.Stop()
				case <-timer.C:
				}
				if life.Err() != nil {
					break
				}
				if _, e = client.Write(block[:n]); e != nil {
					break
				}
			}
			if err != nil {
				break
			}
		}
		client.Close()
		server.Close()
		<-up
	}()
	return ln.Addr().String(), func() { cancel(); ln.Close(); wg.Wait() }, nil
}
