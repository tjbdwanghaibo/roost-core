"""从同一 SHA 的 MMORPG 验收产物复跑 RV-20261201-06。只修改新建的临时副本。"""
import argparse
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("core", type=Path, help="被测 roost-core 检出")
    parser.add_argument("mmo", type=Path, help="test-mmorpg-generated.sh 的 ROOST_GENRE_OUTPUT")
    args = parser.parse_args()
    core, mmo = args.core.resolve(), args.mmo.resolve()
    intact, cli = mmo / "project", mmo / "roost"
    probe = Path(__file__).with_name("held_claim_test.go.txt").resolve()
    helper = core / "scripts/testdata/genre-common/modules.sh"
    rel = Path("game/handler")
    files = [Path("game/components/task/task_bag.go"), rel / "task_bag_test.go", rel / "task_held_test.go"]
    env = {**os.environ, "GOWORK": "off"}
    with tempfile.TemporaryDirectory(prefix="roost-glue-") as tmp:
        work = Path(tmp).resolve()
        partial = work / "partial"
        shutil.copytree(intact, partial)
        manifest = partial / "roost.yaml"
        before = manifest.read_text()
        block = "            bag:\n" + "".join(f"                - {p}\n" for p in files)
        assert before.count(block) == 1
        manifest.write_text(before.replace(block, ""))
        for path in files:
            (partial / path).unlink()

        for name, project in [("intact", intact), ("partial", partial)]:
            report = work / f"{name}.json"
            cmd = ["bash", helper, "verify", cli, core, report, "wallet", "bag", "task"]
            result = subprocess.run(cmd, cwd=project, env=env)
            data = json.loads(report.read_text())
            print(name, "verify exit", result.returncode, "modules", [m["name"] for m in data["modules"]],
                  "checks", [(c["name"], c["ok"]) for c in data["checks"]], flush=True)
            if name == "partial":
                plan = subprocess.check_output([cli, "module", "plan", "bag", "task", "--json"], cwd=project, env=env)
                print("plan glue", json.loads(plan)["glue"], flush=True)
                subprocess.run([cli, "module", "add", "bag", "task"], cwd=project, env=env, check=True)
                print("bridge file present after add", (project / files[0]).exists(), flush=True)
            overlay = {str(project / rel / "review_held_test.go"): str(probe)}
            if name == "partial":
                overlay.update({str(project / p): str(intact / p) for p in files[1:]})
            config = work / f"overlay-{name}.json"
            config.write_text(json.dumps({"Replace": overlay}))
            result = subprocess.run(["go", "test", "-overlay", config, "-count=1", "-v",
                                     "-run", "^TestReviewHeldClaim$", "./game/handler"], cwd=project, env=env)
            print(name, "business scenario exit", result.returncode, flush=True)
            if name == "intact" and result.returncode:
                raise SystemExit("正常对照失败")


if __name__ == "__main__":
    main()
