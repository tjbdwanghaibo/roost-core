package wire

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"os"
	"testing"
	"time"
)

func TestDeliveryChunkGolden(t *testing.T) {
	if DeliveryChunkHeaderSize != 42 || DeliveryMaxAssembly != 384<<10 || DeliveryAssemblyTimeout != 5*time.Second || RelayOpDeliveryChunkUp != 87 || RelayOpDeliveryChunkDown != 72 {
		t.Fatal("incorrect DL1 chunk constants")
	}
	raw, err := os.ReadFile("../spec/relay-delivery-chunks.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors []struct {
		Name     string   `json:"name"`
		Budget   int      `json:"max_frame_payload"`
		Envelope string   `json:"envelope_hex"`
		Chunks   []string `json:"chunks_hex"`
	}
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatal(err)
	}
	kinds := map[string]uint8{"checkpoint": DeliveryCheckpoint, "latest": DeliveryLatest}
	for _, v := range vectors {
		t.Run(v.Name, func(t *testing.T) {
			kind, ok := kinds[v.Name]
			if !ok {
				t.Fatalf("unexpected or duplicate vector %s", v.Name)
			}
			delete(kinds, v.Name)
			envelope, err := hex.DecodeString(v.Envelope)
			if err != nil || len(envelope) <= v.Budget {
				t.Fatalf("not an oversized envelope: %v", err)
			}
			chunks, err := SplitDelivery(envelope, v.Budget, len(envelope))
			if err != nil || len(chunks) != len(v.Chunks) || len(chunks) < 2 {
				t.Fatalf("split: %d chunks, %v", len(chunks), err)
			}
			for _, op := range []uint32{RelayOpDeliveryChunkUp, RelayOpDeliveryChunkDown} {
				var a DeliveryAssembler
				for i, gold := range v.Chunks {
					chunk, err := hex.DecodeString(gold)
					if err != nil || !bytes.Equal(chunks[i], chunk) {
						t.Fatalf("chunk %d: %x != %s (%v)", i, chunks[i], gold, err)
					}
					raw, err := EncodeRelay([]*Packet{{Flags: FlagRelayControl, MsgID: op, Seq: 0, Payload: chunk}}, v.Budget)
					if err != nil {
						t.Fatalf("chunk %d exceeds RS budget: %v", i, err)
					}
					p, err := ReadRelay(bytes.NewReader(raw), v.Budget)
					if err != nil || p.Flags != FlagRelayControl || p.MsgID != op || p.Seq != 0 {
						t.Fatalf("chunk %d RS frame: %+v, %v", i, p, err)
					}
					got, err := a.Push(p.Payload, len(envelope), time.Time{})
					if err != nil || (i < len(chunks)-1 && got != nil) {
						t.Fatalf("chunk %d, unexpected result length %d: %v", i, len(got), err)
					}
					if i == len(chunks)-1 {
						m, err := DecodeDelivery(got)
						if !bytes.Equal(got, envelope) || err != nil || m.Kind != kind {
							t.Fatalf("bad reassembly: %x, %v", got, err)
						}
					}
				}
			}
		})
	}
	if len(kinds) != 0 {
		t.Fatalf("missing vectors: %v", kinds)
	}
}

// 直接构造片，允许表示 SplitDelivery 不会发出的布局及坏信封；off/end 是 data 内下标。
func baselineChunk(data []byte, kind uint8, off, end int) []byte {
	sum := sha256.Sum256(data)
	chunk := []byte{1, kind}
	chunk = binary.BigEndian.AppendUint32(chunk, uint32(len(data)))
	chunk = binary.BigEndian.AppendUint32(chunk, uint32(off))
	chunk = append(chunk, sum[:]...)
	return append(chunk, data[off:end]...)
}

func requireChunkError(t *testing.T, a *DeliveryAssembler, chunk []byte, maxTotal int, now time.Time, want error) {
	t.Helper()
	got, err := a.Push(chunk, maxTotal, now)
	if got != nil || !errors.Is(err, want) || a.buf != nil || a.total != 0 || !a.deadline.IsZero() {
		t.Fatalf("rejection: complete=%d err=%v retained=%d; want nil, %v and reset", len(got), err, cap(a.buf), want)
	}
}

func requireChunkPending(t *testing.T, a *DeliveryAssembler, chunk []byte, maxTotal int, now time.Time) {
	t.Helper()
	if got, err := a.Push(chunk, maxTotal, now); got != nil || err != nil {
		t.Fatalf("partial chunk: complete=%d err=%v", len(got), err)
	}
}

func TestDeliveryChunkBudgetAndOwnership(t *testing.T) {
	data := make([]byte, DeliveryMaxAssembly)
	copy(data, []byte{1, DeliveryCheckpoint, 0, 2, '{', '}'})
	for i := 6; i < len(data); i++ {
		data[i] = byte(i)
	}
	for _, budget := range []int{-1, 0, 1, DeliveryChunkHeaderSize} {
		if chunks, err := SplitDelivery(data, budget, 0); chunks != nil || !errors.Is(err, ErrPacketTooBig) {
			t.Fatalf("budget %d allowed a zero-progress frame: %v", budget, err)
		}
	}
	for _, tc := range []struct {
		data []byte
		max  int
	}{{data, len(data) - 1}, {append(bytes.Clone(data), 0), 0}} {
		if chunks, err := SplitDelivery(tc.data, 64<<10, tc.max); chunks != nil || !errors.Is(err, ErrPacketTooBig) {
			t.Fatalf("oversized envelope: %d chunks, %v", len(chunks), err)
		}
	}
	const budget = 64 << 10
	want := bytes.Clone(data)
	chunks, err := SplitDelivery(data, budget, 0)
	if err != nil {
		t.Fatal(err)
	}
	clear(data) // neither header nor data in a chunk may alias the source
	var a DeliveryAssembler
	var complete []byte
	for i, chunk := range chunks {
		if len(chunk) > budget || (i < len(chunks)-1 && len(chunk) != budget) {
			t.Fatalf("bad chunk length %d", len(chunk))
		}
		complete, err = a.Push(chunk, 0, time.Time{})
		clear(chunk) // a network reader is free to reuse its input buffer
		if err != nil || (i < len(chunks)-1 && complete != nil) || cap(a.buf) > len(want) {
			t.Fatalf("chunk %d: result=%d capacity=%d err=%v", i, len(complete), cap(a.buf), err)
		}
	}
	if !bytes.Equal(complete, want) || a.buf != nil {
		t.Fatal("completed baseline not intact or assembler retained it")
	}
	// A one-byte start must not reserve the advertised total. A later reset must not mutate the previous result.
	tiny := baselineChunk(want, DeliveryCheckpoint, 0, 1)
	requireChunkPending(t, &a, tiny, 0, time.Time{})
	if cap(a.buf) != 1 {
		t.Fatalf("first byte reserved %d bytes", cap(a.buf))
	}
	a.Reset()
	if !bytes.Equal(complete, want) || a.buf != nil {
		t.Fatal("Reset did not release the partial or invalidated the completed baseline")
	}
	requireChunkError(t, &a, baselineChunk(want, DeliveryCheckpoint, 1, 2), 0, time.Time{}, ErrInvalidPacket)
	// A local option may lower the protocol cap, never raise it above the other SDKs' cap.
	binary.BigEndian.PutUint32(tiny[2:6], DeliveryMaxAssembly+1)
	requireChunkError(t, &a, tiny, DeliveryMaxAssembly+1, time.Time{}, ErrPacketTooBig)
	if chunks, err := SplitDelivery(append(bytes.Clone(want), 0), budget, DeliveryMaxAssembly+1); chunks != nil || !errors.Is(err, ErrPacketTooBig) {
		t.Fatalf("large configured limit bypassed hard wire cap: %v", err)
	}
}

func TestDeliveryChunkRejectsBrokenSequence(t *testing.T) {
	data := []byte{1, DeliveryLatest, 0, 2, '{', '}', 'a', 'b', 'c'}
	first := baselineChunk(data, DeliveryLatest, 0, 2)
	next := baselineChunk(data, DeliveryLatest, 2, 3)
	last := baselineChunk(data, DeliveryLatest, 3, len(data))
	now := time.Time{}
	for _, tc := range []struct {
		name  string
		chunk []byte
		edit  func([]byte)
		limit int
		want  error
	}{
		{"short header", next[:41], nil, 0, ErrInvalidPacket},
		{"empty fragment", next[:42], nil, 0, ErrInvalidPacket},
		{"unknown version", next, func(b []byte) { b[0]++ }, 0, ErrInvalidPacket},
		{"event", next, func(b []byte) { b[1] = DeliveryEvent }, 0, ErrInvalidPacket},
		{"switched kind", next, func(b []byte) { b[1] = DeliveryCheckpoint }, 0, ErrInvalidPacket},
		{"switched digest", next, func(b []byte) { b[10] ^= 1 }, 0, ErrInvalidPacket},
		{"switched total", next, func(b []byte) { b[5]++ }, 0, ErrInvalidPacket},
		{"duplicate first/interleaved start", first, nil, 0, ErrInvalidPacket},
		{"gap", last, nil, 0, ErrInvalidPacket},
		{"overlap", next, func(b []byte) { b[9]-- }, 0, ErrInvalidPacket},
		{"offset past end", next, func(b []byte) { binary.BigEndian.PutUint32(b[6:10], math.MaxUint32) }, 0, ErrInvalidPacket},
		{"fragment past end", last, func(b []byte) { b[9]++ }, 0, ErrInvalidPacket},
		{"zero total", next, func(b []byte) { binary.BigEndian.PutUint32(b[2:6], 0) }, 0, ErrInvalidPacket},
		{"short total", next, func(b []byte) { binary.BigEndian.PutUint32(b[2:6], 3) }, 0, ErrInvalidPacket},
		{"advertised total exceeds limit", next, func(b []byte) { binary.BigEndian.PutUint32(b[2:6], math.MaxUint32) }, 0, ErrPacketTooBig},
		{"limit tightened mid-transfer", next, nil, len(data) - 1, ErrPacketTooBig},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var a DeliveryAssembler
			requireChunkPending(t, &a, first, 0, now)
			chunk := bytes.Clone(tc.chunk)
			if tc.edit != nil {
				tc.edit(chunk)
			}
			requireChunkError(t, &a, chunk, tc.limit, now, tc.want)
			requireChunkError(t, &a, next, 0, now, ErrInvalidPacket) // stale continuation cannot finish
		})
	}
}

func TestDeliveryChunkIntegrityAndInnerEnvelope(t *testing.T) {
	data := []byte{1, DeliveryCheckpoint, 0, 2, '{', '}', 'x', 0xff}
	var a DeliveryAssembler
	first := baselineChunk(data, DeliveryCheckpoint, 0, 1)
	last := baselineChunk(data, DeliveryCheckpoint, 1, len(data))
	last[len(last)-1] ^= 1 // same chunk headers, corrupted body
	requireChunkPending(t, &a, first, 0, time.Time{})
	requireChunkError(t, &a, last, 0, time.Time{}, ErrInvalidPacket)
	// Fresh, correct SHA-256, but a different valid inner kind from its outer kind.
	requireChunkError(t, &a, baselineChunk(data, DeliveryLatest, 0, len(data)), 0, time.Time{}, ErrInvalidPacket)
	for _, bad := range [][]byte{nil, {1}, {1, DeliveryLatest, 0, 9, '{', '}'}, {1, DeliveryLatest, 0, 1, '{'},
		{2, DeliveryLatest, 0, 2, '{', '}'}, append([]byte{1, DeliveryLatest, 0, 11}, `{"epoch":1}`...)} {
		if chunks, err := SplitDelivery(bad, 80, 0); chunks != nil || !errors.Is(err, ErrInvalidPacket) {
			t.Fatalf("split malformed DL1 %x: %v", bad, err)
		}
		requireChunkError(t, &a, baselineChunk(bad, DeliveryLatest, 0, len(bad)), 0, time.Time{}, ErrInvalidPacket)
	}
	for kind := 0; kind <= math.MaxUint8; kind++ {
		if uint8(kind) == DeliveryCheckpoint || uint8(kind) == DeliveryLatest {
			continue
		}
		data[1] = uint8(kind)
		if chunks, err := SplitDelivery(data, 80, 0); chunks != nil || !errors.Is(err, ErrInvalidPacket) {
			t.Fatalf("split disallowed kind %d: %v", kind, err)
		}
		requireChunkError(t, &a, baselineChunk(data, uint8(kind), 0, len(data)), 0, time.Time{}, ErrInvalidPacket)
		requireChunkError(t, &a, baselineChunk(data, DeliveryLatest, 0, len(data)), 0, time.Time{}, ErrInvalidPacket)
	}
}

func TestDeliveryChunkDeadline(t *testing.T) {
	data := []byte{1, DeliveryLatest, 0, 2, '{', '}', 1}
	chunks, err := SplitDelivery(data, DeliveryChunkHeaderSize+1, 0) // even a split inside the DL1 header is legal
	if err != nil || len(chunks) != len(data) {
		t.Fatalf("one-byte fragments: %d, %v", len(chunks), err)
	}
	now := time.Time{}
	var a DeliveryAssembler
	requireChunkPending(t, &a, chunks[0], 0, now)
	requireChunkPending(t, &a, chunks[1], 0, now.Add(4*time.Second))
	requireChunkError(t, &a, chunks[2], 0, now.Add(5*time.Second), ErrInvalidPacket) // progress did not renew deadline
	requireChunkPending(t, &a, chunks[0], 0, now)
	restart := now.Add(6 * time.Second)
	requireChunkPending(t, &a, chunks[0], 0, restart) // no stale continuation needed before a fresh transfer
	for _, chunk := range chunks[1 : len(chunks)-1] {
		requireChunkPending(t, &a, chunk, 0, restart)
	}
	got, err := a.Push(chunks[len(chunks)-1], 0, restart.Add(5*time.Second-time.Nanosecond))
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("valid before deadline: %x, %v", got, err)
	}
}
