package skill

// detachedCheckpointPayload gives a rebuilding Runtime its own baseline. The
// other payload records are immutable and reconstructed into independent state.
// Typed candidates reuse the checkpoint reconstruction rules without mixing
// this copy policy with candidate admission or wire decoding.
func detachedCheckpointPayload(payload runtimeCheckpointPayload) runtimeCheckpointPayload {
	// restoreCheckpointPayload reconstructs other mutable records, but takes
	// ownership of the baseline. Give EACH restored Runtime its own baseline.
	baseline := cloneSnapshotDomains(payload.StateMutationBaseline)
	for i := range baseline.Abilities {
		baseline.Abilities[i] = cloneAbilityState(baseline.Abilities[i])
	}
	for i := range baseline.Spawns {
		baseline.Spawns[i] = cloneSpawnState(baseline.Spawns[i])
	}
	for i := range baseline.PersistentStates {
		baseline.PersistentStates[i] = clonePersistentState(baseline.PersistentStates[i])
	}
	payload.StateMutationBaseline = baseline
	return payload
}
