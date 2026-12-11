package sessroute

import (
	"encoding/binary"
	"errors"
	"unicode/utf8"
)

var ErrWire = errors.New("sessroute: invalid v1 payload")

const MaxControlPayload = 4096

func validTag(tag uint16) bool { return tag > 0 && tag <= MaxTag }
func varintSize(u uint64) int {
	n := 1
	for u >= 128 {
		n++
		u >>= 7
	}
	return n
}

// EnvelopeSize returns the exact length emitted by Encode for legal inputs.
func EnvelopeSize(tag uint16, n int) int {
	s := 1 + varintSize(uint64(tag))
	if n > 0 {
		s += 1 + varintSize(uint64(n)) + n
	}
	return s
}
func addTag(dst []byte, field byte, tag uint16) []byte {
	return binary.AppendUvarint(append(dst, field<<3), uint64(tag))
}
func addBytes(dst []byte, field byte, b []byte) []byte {
	return append(binary.AppendUvarint(append(dst, field<<3|2), uint64(len(b))), b...)
}
func Encode(tag uint16, body []byte) ([]byte, error) {
	if !validTag(tag) || len(body) > MaxFrameBody {
		return nil, ErrWire
	}
	p := addTag(make([]byte, 0, EnvelopeSize(tag, len(body))), 1, tag)
	if len(body) > 0 {
		p = addBytes(p, 2, body)
	}
	return p, nil
}

// All keys have a single byte; unknown, duplicate, ill-typed, and overlong
// fields are invalid. Field order itself is not significant in protobuf.
type fields struct {
	tag  uint16
	b    [5][]byte
	seen byte
}

func parse(p []byte, tagField, allowed, required byte, limit int) (fields, error) {
	var f fields
	if len(p) > limit {
		return f, ErrWire
	}
	for len(p) > 0 {
		key := p[0]
		i := key >> 3
		k := key & 7
		p = p[1:]
		bit := byte(1) << i
		if allowed&bit == 0 || f.seen&bit != 0 {
			return f, ErrWire
		}
		f.seen |= bit
		v, n := binary.Uvarint(p)
		if n <= 0 || n != varintSize(v) {
			return f, ErrWire
		}
		p = p[n:]
		if i == tagField {
			if k != 0 || v == 0 || v > MaxTag {
				return f, ErrWire
			}
			f.tag = uint16(v)
		} else {
			if k != 2 || v > uint64(len(p)) {
				return f, ErrWire
			}
			f.b[i] = p[:v:v]
			p = p[v:]
		}
	}
	if f.seen&required != required {
		return f, ErrWire
	}
	return f, nil
}

// Decode returns a read-only view of the body aliased to this packet. Copy it
// before handing it to a consumer which outlives the packet or reuses buffers.
func Decode(payload []byte) (tag uint16, body []byte, err error) {
	f, e := parse(payload, 1, 6, 2, MaxFrameBody+7)
	if e != nil || len(f.b[2]) > MaxFrameBody {
		return 0, nil, ErrWire
	}
	return f.tag, f.b[2], nil
}
func validText(s string) bool {
	return len(s) > 0 && len(s) <= MaxControlPayload && utf8.ValidString(s)
}
func EncodeFence(tag uint16, nonce string) ([]byte, error) {
	if !validTag(tag) || !validText(nonce) {
		return nil, ErrWire
	}
	p := addBytes(addTag(nil, 1, tag), 2, []byte(nonce))
	if len(p) > MaxControlPayload {
		return nil, ErrWire
	}
	return p, nil
}
func DecodeFence(payload []byte) (uint16, string, error) {
	f, e := parse(payload, 1, 6, 6, MaxControlPayload)
	s := string(f.b[2])
	if e != nil || !validText(s) {
		return 0, "", ErrWire
	}
	return f.tag, s, nil
}
func EncodeClosed(group string, tag uint16, admission, reason string) ([]byte, error) {
	if !validTag(tag) || !validText(group) || !validText(admission) || !validText(reason) {
		return nil, ErrWire
	}
	p := addBytes(nil, 1, []byte(group))
	p = addTag(p, 2, tag)
	p = addBytes(p, 3, []byte(admission))
	p = addBytes(p, 4, []byte(reason))
	if len(p) > MaxControlPayload {
		return nil, ErrWire
	}
	return p, nil
}
func DecodeClosed(payload []byte) (string, uint16, string, string, error) {
	f, e := parse(payload, 2, 30, 30, MaxControlPayload)
	g, a, r := string(f.b[1]), string(f.b[3]), string(f.b[4])
	if e != nil || !validText(g) || !validText(a) || !validText(r) {
		return "", 0, "", "", ErrWire
	}
	return g, f.tag, a, r, nil
}
