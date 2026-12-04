package worldtbs_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/skill"
	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
	b "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs/skillbattle"
	"github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs/skillcast"
)

// Frozen historical RESULTS continue to constrain formulas and host semantics.
// Historical WAL/checkpoint bytes stay archived, but are not restart inputs.
func TestHistoricalCampaignResultBytesWithoutRecovery(t *testing.T) {
	for _, name := range []string{"legacy-v1", "combat-v1"} {
		t.Run(name, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("skillbattle", "testdata", name, "legacy.json"))
			if err != nil {
				t.Fatal(err)
			}
			var fixture struct {
				Producer, CombatProfile, CombatSeed string
				Definition                          []byte
				Units                               []w.Unit
				Charges                             map[w.UnitID]int64
				FirstRound, SecondRound             b.Round
				First, Second                       json.RawMessage
			}
			if err := json.Unmarshal(data, &fixture); err != nil {
				t.Fatal(err)
			}
			if fixture.Producer == "" || len(fixture.First) == 0 || len(fixture.Second) == 0 {
				t.Fatal("incomplete historical fixture")
			}
			def, err := skill.Parse(fixture.Definition)
			if err != nil {
				t.Fatal(err)
			}
			env := skill.DefaultCompileEnvironment()
			skillcast.ConfigureEnvironment(&env)
			program, diagnostics := skill.Compile(def, env)
			if program == nil {
				t.Fatal(diagnostics)
			}
			for _, workers := range []int{1, 4} {
				c, err := b.New(b.Config{Program: program, Workers: workers, CombatProfile: fixture.CombatProfile, CombatSeed: fixture.CombatSeed}, fixture.Units, fixture.Charges)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(c.Close)
				for i, round := range []b.Round{fixture.FirstRound, fixture.SecondRound} {
					result, err := c.Step(t.Context(), round)
					if err != nil {
						t.Fatal(err)
					}
					got, err := json.Marshal(result)
					if err != nil {
						t.Fatal(err)
					}
					var want bytes.Buffer
					if err := json.Compact(&want, []json.RawMessage{fixture.First, fixture.Second}[i]); err != nil {
						t.Fatal(err)
					}
					if !bytes.Equal(got, want.Bytes()) {
						t.Fatalf("%s producer=%s workers=%d round=%d result changed\ngot %s\nwant %s", name, fixture.Producer, workers, i+1, got, want.Bytes())
					}
				}
				c.Close()
			}
		})
	}
}
