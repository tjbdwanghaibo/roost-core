package main

import (
	"github.com/spf13/cobra"
	"github.com/tjbdwanghaibo/roost-core/scripts/jolt/internal/roomhost"
	rooms "github.com/tjbdwanghaibo/roost-core/service/physicsroom"
)

func dragonFactory(clip, scene string) func(string) (rooms.PlayWorld, error) {
	return func(key string) (rooms.PlayWorld, error) {
		if key != "jolt-dragon" {
			return nil, rooms.ErrRequestInvalid
		}
		a, err := load(clip, scene)
		if err != nil {
			return nil, err
		}
		return roomhost.Bind(roomhost.Arena[frameDTO]{
			TickInterval: a.step,
			HasSeat: func(n uint64) bool {
				for _, p := range a.scene.Players {
					if uint64(p.ID) == n {
						return true
					}
				}
				return false
			},
			JoinSeat:  func(n uint64) (string, int) { j, status := a.joinSeat(n); return j.Token, status },
			LeaveSeat: func(key string) { a.leaveSeat(key, false) },
			Input: func(key string, seq int64, x, z float64, attack, roll bool) int {
				if roll {
					return 400
				}
				return a.input(key, seq, x, z, attack)
			},
			Snapshot: a.frame,
			Advance:  a.tick,
			Shutdown: a.close,
		}), nil
	}
}
func runRoomOwner(args []string) error {
	var clip, scene string
	return roomhost.RunOwner(args, func(cmd *cobra.Command) {
		f := cmd.PersistentFlags()
		f.StringVar(&clip, "clip", "scripts/jolt/testdata/dragon/TailSweep.battle.json", "owner-local battle clip")
		f.StringVar(&scene, "scene", "scripts/jolt/testdata/dragon/encounter.json", "owner-local dragon encounter")
	}, func(key string) (rooms.PlayWorld, error) { return dragonFactory(clip, scene)(key) })
}
