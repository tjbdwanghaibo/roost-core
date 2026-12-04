//go:build worldtbsmemorycandidatetest

package skillbattle_test

import b "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs/skillbattle"

// Test-only switch: never changes the production default or Config layout.
func init() { contractConstruct = b.NewWithMemoryCandidates }
