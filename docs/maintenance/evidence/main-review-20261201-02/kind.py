import json
from pathlib import Path
import subprocess
import sys

src, cli, out = [Path(x).resolve() for x in sys.argv[1:]]
out.mkdir(parents=True, exist_ok=True)

def run(cwd, args):
    return subprocess.run([str(x) for x in args], cwd=cwd, capture_output=True, text=True)

def checked(cwd, args):
    p = run(cwd, args)
    if p.returncode:
        raise RuntimeError(p.stdout + p.stderr)
    return p

all_registered = True
for case, marker, child in [('before', '', False), ('constant', '', True), ('explicit', 'id=1 ', True)]:
    project = out / case
    checked(out, [cli,'project','new','review','-module','example.com/review','-services','game','-mods','dataengine,nest','-features','dao,entity,nest','-out',project,'--skip-deps'])
    checked(project, ['go','mod','edit','-replace','github.com/tjbdwanghaibo/roost-core='+str(src)])
    entities = project/'game/entities/player'
    entities.mkdir(parents=True, exist_ok=True)
    (entities/'entity.go').write_text('''package player
import (
    "example.com/review/db"
    "github.com/tjbdwanghaibo/roost-core/framework/entity"
)
const EntityKindPlayer entity.EntityKind = 1
//roost:entity '''+marker+'''entityKind=EntityKindPlayer category=entity.EntityCategoryOther
type Player struct {
    *entity.EntityBase
    entity.DaoManager
    dao *db.PlayerDao `dao:"players"`
}
''')
    defs=project/'db/def/player.go'
    defs.write_text('''package dbdef
//roost:dao coll=players db=main dbscope=sid
type PlayerDao struct {
    Name string `store:"1"`
''' + ('    Bag *BagDao `entity:"companion"`\n' if child else '') + '''}
//roost:dao coll=bags db=main dbscope=sid
type BagDao struct { Count int64 `store:"1"` }
''')
    checked(project, [cli,'generate'])
    checked(project, [cli,'id','check'])
    allocation = json.loads((project/'db/companion_manifest.json').read_text())['kinds']['BagDao']['kind'] if child else None
    (project/'internal/registry/review_test.go').write_text('''package registry_test
import ("testing"; "example.com/review/internal/registry")
func TestReviewStartup(t *testing.T) { if err:=registry.RegisterAll();err!=nil{t.Fatal(err)} }
''')
    test = run(project,['go','test','-count=1','-run','^TestReviewStartup$','./internal/registry'])
    print(f'{case}: generate=0 id_check=0 principal_kind=1 companion_kind={allocation} registry_exit={test.returncode}',flush=True)
    print((test.stdout+test.stderr).strip())
    all_registered = all_registered and test.returncode == 0
sys.exit(0 if all_registered else 1)
