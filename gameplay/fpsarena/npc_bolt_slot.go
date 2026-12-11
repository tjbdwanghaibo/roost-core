package fpsarena

// NPCCanBolt reports only whether this live NPC has a free projectile slot.
// Brain uses it as a hint before submitting a normal action; admission still
// revalidates action budget, cooldown and the live cap on the world owner.
func (w *World) NPCCanBolt(id uint64) bool {
	npc := (w.battle != nil && id > battleObservers && id <= battleSeats) || (w.imported != nil && id > uint64(w.imported.level.players) && id <= uint64(len(w.seats)))
	return npc && w.states[id-1].HP > 0 && w.seats[id-1].bolts < maxBoltsPerSeat
}
