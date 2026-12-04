package handler_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"example.com/worldtbs-owner-check/game/modules/worldowners"
	state "example.com/worldtbs-owner-check/game/modules/worldtbsstate"
)

// State deliberately excludes Unit from ordinary JSON: its explicit versioned
// codec owns that wire schema. Test evidence must not silently omit the units.
type ownerRows map[int64]state.Snapshot
type ownerWireRow struct {
	StateV1  string `json:"state_v1"`
	Revision uint64 `json:"revision"`
}

func (rows ownerRows) MarshalJSON() ([]byte, error) {
	wire := map[int64]ownerWireRow{}
	for id, row := range rows {
		encoded, err := state.Encode(row.State)
		if err != nil {
			return nil, err
		}
		wire[id] = ownerWireRow{encoded, row.Revision}
	}
	return json.Marshal(wire)
}
func (rows *ownerRows) UnmarshalJSON(data []byte) error {
	wire := map[int64]ownerWireRow{}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	result := ownerRows{}
	for id, row := range wire {
		decoded, err := state.Decode(row.StateV1)
		if err != nil {
			return err
		}
		full, err := worldowners.EntityID(id)
		if err != nil || int64(decoded.Unit.ID) != full {
			return fmt.Errorf("invalid evidence entity identity: %d", id)
		}
		value, err := state.Read(decoded, row.Revision)
		if err != nil {
			return err
		}
		result[id] = value
	}
	*rows = result
	return nil
}
func checkOwnerEvidenceRoundTrip(t *testing.T, rows ownerRows) {
	t.Helper()
	data, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	var restored ownerRows
	if err = json.Unmarshal(data, &restored); err != nil || !reflect.DeepEqual(restored, rows) {
		t.Fatal("evidence codec lost authority fields", err)
	}
}
