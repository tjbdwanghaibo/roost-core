//go:build worldtbsmemorycandidate

package handler_test

import "example.com/worldtbs-owner-check/game/modules/worldcampaign"

const ownerMemoryCandidates = true

var ownerNewSkillCampaign = worldcampaign.NewSkillCampaignWithMemoryCandidates
var ownerNewPersistentSkillCampaign = worldcampaign.NewPersistentSkillCampaignWithMemoryCandidates
