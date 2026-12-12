import json, shutil, subprocess, sys
from pathlib import Path

base = Path(sys.argv[1]).resolve()
scratch = Path(sys.argv[2]).resolve()
cli = Path(sys.argv[3]).resolve()
core = Path(sys.argv[4]).resolve()
manifest = Path('db/companion_manifest.json')
player = Path('game/entities/player/entity.go')
bag = Path('game/entities/bag/entity_declared.go')

def command(*args):
    proc = subprocess.run(args,cwd=root,stdout=subprocess.PIPE,stderr=subprocess.STDOUT,text=True)
    print('$',*args, 'exit',proc.returncode)
    for line in proc.stdout.splitlines():
        if not line.startswith(('==>', 'generated:', 'unchanged:', 'core replaced','all files up','next:')):
            print(line)
    return proc.returncode

def start(name, template):
    global root
    print('\n##', name, flush=True)
    root = scratch/name
    shutil.copytree(template,root)
    command('go','mod','edit','-replace','github.com/tjbdwanghaibo/roost-core='+str(core))
    command('go','mod','edit','-require','github.com/tjbdwanghaibo/roost-core@v1.64.0')

def report():
    ledger=json.loads((root/manifest).read_text())
    print('ledger', {k:ledger.get(k) for k in ('entities','kinds','retired')})
    for f in sorted(root.glob('game/entities/*/*.go')):
        for line in f.read_text().splitlines():
            if line.startswith('//roost:entity '):print(f.name, line)

def verify():
    command(cli,'generate')
    command(cli,'id','check')
    report()
    command('go','test','-count=1','-v','-run','^TestBuilders$','./internal/registry')

def move():
    command(cli,'id','reassign','BagDao','--kind','3')
    report()

start('baseline',base)
for f in root.glob('internal/registry/review*test.go'):
    f.unlink()
(root/'internal/registry/review_test.go').write_text("""package registry_test
import ("testing"; "runtime"; "reflect"; "example.com/review/internal/registry"; "github.com/tjbdwanghaibo/roost-core/framework/entity")
func TestBuilders(t *testing.T) {
 if err:=registry.RegisterAll(); err!=nil {t.Fatal(err)}
 for _,kind:=range []entity.EntityKind{1,2,3,4,5} {
  b:=entity.GetEntityBuilderParam(kind)
  if b==nil { t.Logf("kind=%d absent",kind); continue }
  id,err:=entity.BuildEntityID(9001,kind)
  if err!=nil {t.Fatal(err)}
  t.Logf("kind=%d id=%d builder=%s",kind,id,runtime.FuncForPC(reflect.ValueOf(b.Builder).Pointer()).Name())
 }
}
""")
command(cli,'generate')
(root/player).write_text((root/player).read_text().replace('entityKind=EntityKindPlayer','id=2'))
(root/player.parent/'kind.go').unlink()
command(cli,'generate')
command(cli,'id','check')
print('remove legacy generated definition only, keep ledger')
(root/bag).unlink()
verify()
baseline=root
start('stale',baseline)
old=(root/player).read_text()
(root/player).write_text(old.replace('id=2','id=1'))
move()
(root/player).write_text(old)
command(cli,'generate')
command(cli,'id','next','entity')
command(cli,'add','entity','Pet')
verify()
start('readonly',baseline)
(root/bag).chmod(0o444)
move()
(root/bag).chmod(0o644)
move()
verify()
start('private',scratch/'stale')
pet=Path('game/entities/pet/entity.go')
normal=(root/pet).read_text()
dep=root/'internal/number'
dep.mkdir()
(dep/'number.go').write_text('package number\nconst Value = 5\n')
(root/pet).write_text(normal.replace('import ', 'import "example.com/review/internal/number"\nimport ',1).replace('//roost:entity id=4','const petKind entity.EntityKind = number.Value\n//roost:entity id=4 entityKind=petKind'))
command(cli,'generate')
(root/pet).write_text(normal)
verify()
start('names',baseline)
command(cli,'add','entity','BagDao')
verify()
command(cli,'id','reassign','BagDao','--kind','5')
verify()
start('filename',scratch/'stale')
path=root/pet
path.rename(path.with_name('entity_declared.go'))
command(cli,'id','release','4')
verify()
command(cli,'id','next','entity')
start('rename',baseline)
dao=root/'db/def/player.go'
dao.write_text(dao.read_text().replace('BagDao','SatchelDao'))
command(cli,'id','rename','BagDao','SatchelDao')
verify()
