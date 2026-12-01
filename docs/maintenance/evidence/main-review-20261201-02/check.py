import subprocess
import sys
from pathlib import Path

src, cli, root = (Path(x).resolve() for x in sys.argv[1:])
def run(args, cwd, check=True):
    p=subprocess.run([str(x) for x in args],cwd=cwd,text=True,capture_output=True)
    if check and p.returncode:
        raise RuntimeError(p.stdout+p.stderr)
    return p
run([cli,'project','new','review','-module','example.com/review','-services','game','-mods','dataengine,nest','-features','dao,entity,nest','-out',root,'--skip-deps'],root.parent)
run(['go','mod','edit','-replace','github.com/tjbdwanghaibo/roost-core='+str(src)],root)
cfg=root/'configs/service/config.game.yaml'
old=cfg.read_text()
assert '\nremote_entity:\n' not in old
parent=root/'game/entities/player/entity.go'
parent.parent.mkdir(parents=True,exist_ok=True)
parent.write_text('''package player
import ("example.com/review/db"; "github.com/tjbdwanghaibo/roost-core/framework/entity")
const EntityKindPlayer entity.EntityKind = 1
//roost:entity id=1 entityKind=EntityKindPlayer category=entity.EntityCategoryOther
type Player struct { *entity.EntityBase; entity.DaoManager; dao *db.PlayerDao `dao:"players"` }
''')
(root/'db/def/player.go').write_text('''package dbdef
//roost:dao coll=players db=main dbscope=sid
type PlayerDao struct { Name string `store:"1" remoteview:"public"` }
''')
run([cli,'generate'],root)
new=cfg.read_text()
assert '\nremote_entity:\n' in new and '\nredis:\n' in new
print('fresh project with mounted view: remote_entity=True redis=True')
cfg.write_text(old)
check=run([cli,'generate','--check'],root,False)
print('stale config only: check_exit=',check.returncode, 'output=',check.stdout.strip(),check.stderr.strip())
print('after check: remote_entity=', '\nremote_entity:\n' in cfg.read_text())
stale = check.returncode
def inspect_config():
    result=run([cli,'config','check','--service','game'],root,False)
    print('config check:',result.returncode,(result.stdout+result.stderr).strip())
inspect_config()
run([cli,'generate'],root)
print('after normal generate: same_as_initial=',cfg.read_text()==new,'remote_entity=', '\nremote_entity:\n' in cfg.read_text())
inspect_config()
# A stale Go generator output is detected by the same checker.
wire=root/'game/entities/player/player_gen_wire.go'
wire.unlink()
check=run([cli,'generate','--check'],root,False)
print('stale generated Go control:',check.returncode,check.stdout.strip(),check.stderr.strip())

sys.exit(0 if stale!=0 and check.returncode!=0 else 1)
