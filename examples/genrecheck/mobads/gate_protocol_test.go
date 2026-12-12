//go:build mobagate

package mobads

// Local fixture protocol carried inside the real Gate's RS packets. The outer
// RS request sequence is per connection; the DS intent sequence is per seat.
const (
	gateJoinID  = 42001 // Empty protobuf; the seat comes exclusively from the authenticated session.
	gateInputID = 42002 // Protobuf bytes field 1 = the unchanged 7-byte DS intent.
	gateFrameID = 42003 // Push + Sync, payload = one RF v2 full or delta, scoped per seat.
)
