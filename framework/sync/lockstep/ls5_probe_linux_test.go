//go:build linux && single_room_study && repair_measure && rolling_history && lockstep_history5 && !repair_oracle

package lockstep

import (
	"bytes"
	"errors"
	"reflect"
	"testing"
)

func TestLS5CommitIsAfterHistoryBeforeBroadcast(t *testing.T) {
	lane := newRecordingTransport()
	m, err := NewMatch(MatchConfig{Sequencer: SequencerConfig{Players: []PlayerID{1}, MaxInputBytes: 8}, Datagrams: lane})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if err := m.Attach(1, 7); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SubmitInput(1, 1, []byte("first")); err != nil {
		t.Fatal(err)
	}
	var committed []Frame
	ctx := WithLS5CommitObserver(t.Context(), func(f Frame) {
		if m.NextFrame() != f.ID+1 || m.History().Latest() != f.ID || !reflect.DeepEqual(m.History().ReadRange(f.ID, 1), []Frame{f}) {
			t.Fatal("callback did not see the advanced, appended frame")
		}
		if len(lane.datagrams[7]) != len(committed) {
			t.Fatal("callback ran after broadcast")
		}
		committed = append(committed, f)
	})
	for i := range 4 {
		if _, err := m.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		if len(committed) != i+1 || len(lane.datagrams[7]) != i+1 || !bytes.Equal(lane.datagrams[7][i], EncodeBroadcast(committed[max(0, i-2):])) {
			t.Fatalf("changed default current+two-predecessor wire broadcast at %d", i+1)
		}
	}
	lane.failing[7] = errors.New("send failed")
	if _, err := m.Tick(ctx); !errors.Is(err, lane.failing[7]) || len(committed) != 5 || committed[4].ID != 5 {
		t.Fatal("send failure lost the authoritative commit or its error")
	}
	delete(lane.failing, 7)
	if _, err := m.Tick(t.Context()); err != nil || len(committed) != 5 {
		t.Fatal("probe escaped its owner's Tick context")
	}
}
