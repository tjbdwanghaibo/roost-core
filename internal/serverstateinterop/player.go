//go:build ignore

// Loopback fixture client: the production robot transport, real enter ticket, one held session.
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/tjbdwanghaibo/roost-core/robot/transport"
)

func main() {
	s := bufio.NewScanner(os.Stdin)
	if !s.Scan() {
		panic("missing enter ticket on stdin")
	}
	c, err := transport.DialPlayerTCP(context.Background(), transport.Config{Endpoint: os.Args[1], DialTimeout: 3 * time.Second})
	if err != nil {
		panic(err)
	}
	defer c.Close()
	guard := time.AfterFunc(7*time.Second, func() { _ = c.Close() })
	p := transport.AuthPacket(s.Text())
	p.Seq = 1
	if err := c.WritePackets([]*transport.Packet{p}); err != nil {
		panic(err)
	}
	ack, err := c.ReadPacket()
	if len(os.Args) == 3 && os.Args[2] == "refused" {
		if !guard.Stop() || !errors.Is(err, io.EOF) {
			panic(fmt.Sprintf("expected peer rejection before the read deadline, got: %v", err))
		}
		fmt.Println("refused")
		return
	}
	if err != nil || ack.MsgID != 0 || ack.Seq != 1 || len(ack.Payload) != 0 {
		panic(fmt.Sprintf("no successful auth ack: %v", err))
	}
	guard.Stop()
	fmt.Println("authenticated")
	s.Scan() // The fixture closes stdin to disconnect; credentials never appear in argv or logs.
}
