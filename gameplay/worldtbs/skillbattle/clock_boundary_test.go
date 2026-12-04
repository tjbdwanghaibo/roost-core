package skillbattle

import (
	"errors"
	"math"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs/skillcast"
)

func TestNextRoundDoesNotOfferAnUnrepresentableClock(t *testing.T) {
	c := &Campaign{}
	c.state.Control.Round = math.MaxInt64 - 1
	if next, err := c.NextRound(); err != nil || next != math.MaxInt64 {
		t.Fatal(next, err)
	}
	c.state.Control.Round = math.MaxInt64
	if next, err := c.NextRound(); next != 0 || !errors.Is(err, skillcast.ErrRound) {
		t.Fatal("unusable next round offered", next, err)
	}
}
