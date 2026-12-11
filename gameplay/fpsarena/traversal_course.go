package fpsarena

import "sync"

// Fixed traversal test crates. Coordinates relative to each station's level apron (metres).
// This optional collision course never changes the original map or the ordinary replication set.
var trainingCrates = [...]box{
	{Vec3{-10, 0, -25}, Vec3{-7, .55, -22}},
	{Vec3{-6, 0, -25}, Vec3{-3, 1.05, -22}},
	{Vec3{-2, 0, -25}, Vec3{4, 1.50, -22}},
}

var sharedTraversalScene = sync.OnceValue(func() *scene {
	s := buildScene()
	for _, c := range sites {
		for _, b := range trainingCrates {
			s.addBox(box{lo: add(c, b.lo), hi: add(c, b.hi)})
		}
	}
	s.tree = nil
	s.build(0, len(s.items))
	return s
})
