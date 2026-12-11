package fpsarenacheck

import (
	"context"
	"io"
	"net"
	"time"

	"github.com/tjbdwanghaibo/roost-core/infra/base/worker"
)

// 取消可打断 Accept/Read/Write；离开任务时要么自行 Close，要么等回已启动的 Close。
func closeWithContext(ctx context.Context, c io.Closer) func() {
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(done)
		c.Close()
	})
	return func() {
		if stop() {
			c.Close()
		} else {
			<-done
		}
	}
}

func uplink(server, client net.Conn) benchJob {
	return func() {
		// 即使 io.Copy panic，也要唤醒等待读取服务端的下行任务。
		defer server.Close()
		io.Copy(server, client)
	}
}

// Single-use loopback link for seat 1. Only server→client bytes are paced. This is not a
// packet-loss model (TCP, congestion control and segment headers are not simulated).
func limitedDownlink(ctx context.Context, pool *worker.Pool[benchJob], target string, kib int) (string, error) {
	ln, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		return "", e
	}
	if e = pool.TryGo(func() {
		release := closeWithContext(ctx, ln)
		defer release()
		client, e := ln.Accept()
		if e != nil {
			return
		}
		closeClient := closeWithContext(ctx, client)
		defer closeClient()
		server, e := (&net.Dialer{}).DialContext(ctx, "tcp", target)
		if e != nil {
			return
		}
		closeServer := closeWithContext(ctx, server)
		defer closeServer()
		if e = pool.TryGo(uplink(server, client), benchJob.run); e != nil {
			return
		}
		var block [1024]byte
		for {
			n, err := server.Read(block[:])
			if n > 0 {
				timer := time.NewTimer(time.Second * time.Duration(n) / time.Duration(kib*1024))
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
				if ctx.Err() != nil {
					return
				}
				if _, e = client.Write(block[:n]); e != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}, benchJob.run); e != nil {
		ln.Close()
		return "", e
	}
	return ln.Addr().String(), nil
}
