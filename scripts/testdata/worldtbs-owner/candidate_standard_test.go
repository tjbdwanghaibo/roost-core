//go:build !worldtbsmemorycandidate

package handler_test

import "example.com/worldtbs-owner-check/game/modules/worldcampaign"

// Test-only constructor selection. Production chooses its public entry directly.
const ownerMemoryCandidates = false

var ownerNewSkillCampaign = worldcampaign.NewSkillCampaign
var ownerNewPersistentSkillCampaign = worldcampaign.NewPersistentSkillCampaign
