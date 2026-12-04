package skillcast

import "github.com/tjbdwanghaibo/roost-core/gameplay/skill"

// Snapshot is one consistent, JSON-serializable control boundary. Checksum
// covers the entire envelope (including Host and line bindings), not just the
// Runtime payload. It detects corruption; it is NOT authentication. Snapshots
// and charge balances must come from trusted server state, never a client.
// Released bindings are removed from Pending; keep Advance releases alongside
// the same in-process candidate and Plan. This is not a battle restart boundary.
type Snapshot struct {
	Version        uint32                  `json:"version"`
	ProgramID      string                  `json:"program_id"`
	GameplayDigest string                  `json:"gameplay_digest"`
	Round          uint64                  `json:"round"`
	Runtime        skill.RuntimeCheckpoint `json:"runtime"`
	Host           HostSnapshot            `json:"host"`
	Pending        []Binding               `json:"pending"`
	Checksum       string                  `json:"checksum"`
}

func checkpointControlRuntime(c *Controller, snapshot *Snapshot) error {
	var err error
	snapshot.Runtime, err = c.runtime.Checkpoint()
	return err
}

func restoreControlRuntime(c *Controller, snapshot Snapshot, resolver skill.ProgramResolver) (*skill.Runtime, error) {
	return skill.RestoreRuntime(c.host, runtimeOptions(), snapshot.Runtime, resolver)
}
