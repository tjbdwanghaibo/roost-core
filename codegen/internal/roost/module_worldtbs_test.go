package roost

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// Both modules remain useful alone. The second arrival writes exactly one owned
// glue group, in either order; real generated packages prove the startup catalog,
// skill runtime and TBS ledger cooperate without changing either base count.
func TestModuleWorldtbsSkillbookInstallOrdersAndVerify(t *testing.T) {
	if testing.Short() {
		t.Skip("generates projects and runs their module scenarios, build and vet")
	}
	t.Parallel()
	glueFiles := []string{
		"game/modules/skillbook/worldtbs_environment.go",
		"game/modules/skills/worldtbs_volley.json",
		"game/modules/worldcampaign/memory_candidate_test.go",
		"game/modules/worldcampaign/skillbook.go",
		"game/modules/worldcampaign/skillbook_test.go",
	}
	for _, order := range []struct {
		name, first, second string
		count               int
	}{
		{"worldfirst", "worldtbs", "skillbook", 4},
		{"bookfirst", "skillbook", "worldtbs", 11},
	} {
		t.Run(order.name, func(t *testing.T) {
			root, roost, _ := moduleProject(t, order.name)
			roost("module", "add", order.first)
			manifest, err := LoadManifest(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(manifest.Modules) != 1 {
				t.Fatalf("standalone %s pulled another module: %+v", order.first, manifest.Modules)
			}
			if _, ok := manifest.Modules[order.second]; ok {
				t.Fatalf("optional peer %s was installed eagerly", order.second)
			}
			for _, rel := range glueFiles {
				if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); !os.IsNotExist(err) {
					t.Fatalf("standalone module wrote glue %s: %v", rel, err)
				}
			}
			verifyWorldtbsSkillbook(t, root, map[string][2]int{order.first: {order.count, 0}})

			before := moduleProjectDigest(t, root)
			var plan ModulePlan
			if err := json.Unmarshal([]byte(roost("module", "plan", order.second, "--json")), &plan); err != nil {
				t.Fatal(err)
			}
			if moduleProjectDigest(t, root) != before {
				t.Fatal("planning optional worldtbs+skillbook changed the consumer")
			}
			if len(plan.Glue) != 1 {
				t.Fatalf("expected exactly the optional glue group: %+v", plan.Glue)
			}
			glue := plan.Glue[0]
			if glue.Module != "worldtbs" || glue.With != "skillbook" || glue.Verify == nil || glue.Verify.Pass != 13 || glue.Verify.Run != "^TestWithWorldtbsSkillbook" || !reflect.DeepEqual(glue.Files, glueFiles) {
				t.Fatalf("wrong glue ownership, files or incremental count: %+v", glue)
			}
			if !reflect.DeepEqual(glue.Verify.Packages, []string{"./game/modules/worldcampaign"}) {
				t.Fatalf("wrong combination scenario package: %+v", glue.Verify)
			}
			output := roost("module", "add", order.second)
			if !strings.Contains(output, "glue worldtbs with skillbook: written") {
				t.Fatalf("second module did not report its glue:\n%s", output)
			}
			manifest, err = LoadManifest(root)
			if err != nil {
				t.Fatal(err)
			}
			owned := slices.Clone(manifest.Modules["worldtbs"].With["skillbook"])
			slices.Sort(owned)
			if !reflect.DeepEqual(owned, glueFiles) || len(manifest.Modules["skillbook"].With) != 0 {
				t.Fatalf("combination ownership is not isolated: %+v", manifest.Modules)
			}
			if len(manifest.Modules["worldtbs"].Requires) != 0 || manifest.Modules["worldtbs"].Runtime != nil {
				t.Fatal("optional glue added a mandatory dependency or automatic world campaign startup")
			}
			for _, rel := range glueFiles {
				body, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
				// Nested Go literals legitimately contain "{{"; only the actual
				// module token indicates an unrendered template. Build/vet below
				// validate the generated Go source itself.
				if err != nil || strings.Contains(string(body), "{{MODULE}}") {
					t.Fatalf("glue missing or unrendered: %s: %v", rel, err)
				}
			}
			verifyWorldtbsSkillbook(t, root, map[string][2]int{
				"worldtbs":           {4, 0},
				"skillbook":          {11, 0},
				"worldtbs+skillbook": {13, 0},
			})
			roost("generate", "--check")
			before = moduleProjectDigest(t, root)
			roost("module", "add", order.second, order.first)
			if moduleProjectDigest(t, root) != before {
				t.Fatal("reinstalling worldtbs+skillbook changed the consumer")
			}
		})
	}
}

func verifyWorldtbsSkillbook(t *testing.T, root string, want map[string][2]int) {
	t.Helper()
	report, err := VerifyModules(context.Background(), root, nil, nil)
	got := moduleVerifyPassed(t, report)
	if err != nil || !report.OK || len(report.Modules) != len(want) || !reflect.DeepEqual(got, want) {
		t.Fatalf("worldtbs/skillbook verification = %v, err=%v, want %v\n%+v", got, err, want, report)
	}
	for _, result := range report.Modules {
		if !result.OK {
			t.Fatalf("failed scenario: %+v", result)
		}
	}
	if len(report.Checks) != 4 {
		t.Fatalf("missing generated project checks: %+v", report.Checks)
	}
	for _, check := range report.Checks {
		if !check.OK {
			t.Fatalf("failed generated project check: %+v", check)
		}
	}
}
