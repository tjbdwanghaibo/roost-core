// Package observation is the fixture's only shared wire contract. Reading an
// observation does not import a simulator or run any physics in the consumer.
package observation

import (
	"fmt"
	"math"

	"google.golang.org/protobuf/proto"
)

const (
	Play             = "two-body-probe"
	FirstBody uint64 = 71
	BodyCount        = 2
)

// Read checks the full baseline (including the other seat) and who it was
// addressed to before returning the sampled body. Unmarshal checks required fields.
func Read(payload []byte, recipient uint64) (uint64, *Body, error) {
	var s Sample
	if err := proto.Unmarshal(payload, &s); err != nil {
		return 0, nil, err
	}
	if recipient < FirstBody || recipient >= FirstBody+BodyCount || s.GetRecipient() != recipient || len(s.Bodies) != BodyCount {
		return 0, nil, fmt.Errorf("wrong observation: recipient %d (want %d), %d bodies", s.GetRecipient(), recipient, len(s.Bodies))
	}
	for i, body := range s.Bodies {
		if body.GetId() != FirstBody+uint64(i) {
			return 0, nil, fmt.Errorf("unexpected body %d at index %d", body.GetId(), i)
		}
		for _, x := range []float32{body.GetX(), body.GetY(), body.GetZ()} {
			if math.IsNaN(float64(x)) || math.IsInf(float64(x), 0) {
				return 0, nil, fmt.Errorf("non-finite centre for body %d", body.GetId())
			}
		}
	}
	return s.GetCompletedSteps(), s.Bodies[recipient-FirstBody], nil
}
