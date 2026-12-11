// routegate speaks RS v2 TCP to a real Gate. It has no owner address, token
// exchange, test-only grant installation, or fallback path to a direct FPS socket.
package main

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sync"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute/gateclient"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
)

type command struct {
	Op            string
	ID            uint32
	Hex           string
	Room          int64  `json:"room,string"`
	Epoch         uint64 `json:"epoch,string"`
	Round         uint64 `json:"round,string"`
	Mode, Replace string
	Handle        uint64
	Input         fpsarena.Input
}

func run() error {
	addr := flag.String("gate", "", "TCP Gate host:port")
	manifest := flag.String("manifest", "", "generated protocol manifest.json (required)")
	limit := flag.Int("max-payload", 512<<10, "Gate RS payload byte limit")
	generation := flag.Uint64("generation", 0, "optional monotonic login generation")
	timeout := flag.Duration("timeout", 5*time.Second, "handshake/write/access/baseline deadline")
	flag.Parse()
	if *addr == "" || *manifest == "" {
		return errors.New("-gate and -manifest are required; ticket comes from ROOST_GATE_TICKET")
	}
	raw, err := os.ReadFile(*manifest)
	if err != nil {
		return err
	}
	p, err := sessroute.ReadFPSManifest(raw)
	if err != nil {
		return err
	}
	if p.AccessRequest == 0 || p.AccessResponse == 0 {
		return errors.New("manifest lacks RoomAccess")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	c, err := gateclient.Dial(ctx, *addr, os.Getenv("ROOST_GATE_TICKET"), *generation, gateclient.Config{Catalog: p.FPS, MaxPayload: *limit, Timeout: *timeout})
	if err != nil {
		return err
	}
	defer c.Close()
	var lock, outLock sync.Mutex
	var current *gateclient.Handle
	var serial uint64
	emit := func(v any) { outLock.Lock(); defer outLock.Unlock(); _ = json.NewEncoder(os.Stdout).Encode(v) }
	emit(map[string]any{"kind": "authenticated", "profile": p.FPS.Profile()})
	ended := make(chan error, 2)
	go func() {
		for {
			e, err := c.Read()
			if err != nil {
				ended <- err
				return
			}
			r := map[string]any{"kind": e.Kind, "seq": e.Seq, "id": e.MsgID, "wireBytes": e.WireBytes}
			if e.Fault != nil {
				r["fault"] = e.Fault.Error()
			}
			lock.Lock()
			if e.Kind == gateclient.Installed && e.Handle != current {
				serial++
				current = e.Handle
			}
			if e.Handle != nil && e.Handle == current {
				r["handle"] = serial
			}
			lock.Unlock()
			if e.Kind == gateclient.Installed {
				r["admission"] = e.Handle.Admission()
			}
			if e.Frame != nil {
				r["tick"] = fmt.Sprint(e.Frame.Tick)
				r["worldEpoch"] = fmt.Sprint(e.Frame.WorldEpoch)
				r["bodyBytes"] = e.Frame.BodyBytes
				r["events"] = e.Frame.Events
				r["shots"] = e.Frame.Shots
			}
			if e.Game != nil {
				r["hex"] = hex.EncodeToString(e.Game.Payload)
			}
			emit(r)
		}
	}()
	go func() {
		s := bufio.NewScanner(os.Stdin)
		s.Buffer(make([]byte, 4096), 4<<20)
		for s.Scan() {
			var q command
			var seq uint32
			err := json.Unmarshal(s.Bytes(), &q)
			if err == nil {
				switch q.Op {
				case "quit":
					ended <- nil
					return
				case "heartbeat":
					seq, err = c.Heartbeat()
				case "game":
					var b []byte
					b, err = hex.DecodeString(q.Hex)
					if err == nil {
						seq, err = c.Game(q.ID, b)
					}
				case "access":
					seq, err = c.Access(gateclient.AccessRequest{RequestID: p.AccessRequest, ResponseID: p.AccessResponse, RoomID: q.Room, Epoch: q.Epoch, Round: q.Round, FrameMode: q.Mode, ReplaceAdmission: q.Replace})
				case "input":
					lock.Lock()
					h, n := current, serial
					lock.Unlock()
					if q.Handle == 0 || q.Handle != n || h == nil {
						err = gateclient.ErrStale
					} else {
						seq, err = h.Submit(q.Input)
					}
				default:
					err = errors.New("unknown op; use game, access, input, heartbeat or quit")
				}
			}
			if err != nil {
				emit(map[string]any{"error": err.Error()})
			} else {
				emit(map[string]any{"sent": q.Op, "seq": seq})
			}
		}
		ended <- s.Err()
	}()
	select {
	case err := <-ended:
		if errors.Is(err, io.EOF) {
			return errors.New("Gate disconnected")
		}
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
