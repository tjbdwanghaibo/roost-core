package roost

import (
	"os"
	"path/filepath"
	"testing"
)

// The optional owner module must not turn the original worldtbs/skillbook pair
// into mandatory persistence. Exercise both arrivals through real generation,
// all module scenarios, build/vet, ID allocation and generate --check.
func TestModuleWorldtbsOwnerInstallOrdersAndVerify(t *testing.T) {
	if testing.Short() {
		t.Skip("generates two complete consumer projects")
	}
	for _, order := range []struct{ name, first, second string }{
		{"ownerfirst", "worldtbs_owner", "skillbook"},
		{"bookowner", "skillbook", "worldtbs_owner"},
	} {
		t.Run(order.name, func(t *testing.T) {
			root, roost, _ := moduleProject(t, order.name)
			roost("module", "add", order.first)
			want := map[string][2]int{"skillbook": {11, 0}}
			if order.first == "worldtbs_owner" {
				want = map[string][2]int{"worldtbs": {4, 0}, "worldtbs_owner": {8, 0}}
			}
			verifyWorldtbsSkillbook(t, root, want)
			for _, rel := range []string{"game/modules/worldcampaign/owner_skillbook.go", "game/modules/worldcampaign/owner_skillbook_test.go"} {
				if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); !os.IsNotExist(err) {
					t.Fatalf("standalone module wrote peer glue %s: %v", rel, err)
				}
			}
			roost("module", "add", order.second)
			verifyWorldtbsSkillbook(t, root, map[string][2]int{
				"worldtbs": {4, 0}, "skillbook": {11, 0}, "worldtbs+skillbook": {13, 0}, "worldtbs_owner": {8, 0}, "worldtbs_owner+skillbook": {2, 0},
			})
			manifest, err := LoadManifest(root)
			if err != nil {
				t.Fatal(err)
			}
			if manifest.Modules["worldtbs"].Runtime != nil || len(manifest.Modules["worldtbs"].Requires) != 0 {
				t.Fatal("owner opt-in changed the lightweight base contract")
			}
			if manifest.Modules["worldtbs_owner"].Runtime != nil {
				t.Fatal("owner installation started an automatic battle runtime")
			}
			roost("id", "check")
			roost("generate", "--check")
			before := moduleProjectDigest(t, root)
			roost("module", "add", "worldtbs_owner", "worldtbs", "skillbook")
			if moduleProjectDigest(t, root) != before {
				t.Fatal("reinstall changed an accepted consumer")
			}
		})
	}
}
