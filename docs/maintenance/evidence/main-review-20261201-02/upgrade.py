import subprocess
import sys
from pathlib import Path

old,new,out = (Path(x).resolve() for x in sys.argv[1:])
out.mkdir(parents=True,exist_ok=True)
def run(cmd, cwd, **kwargs):
    return subprocess.run([str(x) for x in cmd], cwd=cwd, capture_output=True, **kwargs)
def checked(cmd, cwd, **kwargs):
    p=run(cmd,cwd,**kwargs)
    if p.returncode: raise RuntimeError(p.stderr.decode()+p.stdout.decode())
    return p.stdout
for tree, name in [(old,'old'),(new,'new')]:
    checked(['go','build','-o',out/(name+'-dao'),'./codegen/cmd/dao'], tree)
checked(['go','build','-o',out/'roost','./codegen/cmd/roost'],new)
for label,field in [('scalar','int32'),('listmap','map[string][]int32')]:
    schema={}
    defs=out/(label+'-defs'); defs.mkdir(exist_ok=True)
    (defs/'profile.go').write_text('package def\n//roost:dao coll=profiles db=game\ntype ProfileDao struct { Scores '+field+' `store:"1"` }\n')
    for version in ['old','new']:
        dest=out/(label+'-'+version)
        dest.mkdir(exist_ok=True)
        checked([out/(version+'-dao'),'-def',defs,'-out',dest,'-pkg','db'],out)
        schema[version]=dest/'dao_sync.proto'
    verify=run([out/'roost','framework','verify-dao-sync','--previous',schema['old'],'--current',schema['new']],out)
    print(label,'verify_exit=',verify.returncode, (verify.stdout+verify.stderr).decode().strip())
    if label=='listmap':
        for version,p in schema.items():
            print(version, [line.strip() for line in p.read_text().splitlines() if line.startswith('message SyncList')])
        payload=b'entity_id: 7 scores { value { key: "rank" value { values: 11 values: 29 } } } sync_format: 3\n'
        for writer, reader in [('old','new'),('new','old')]:
            data=checked(['protoc','--proto_path=.', '--encode=roost.dao.sync.SyncProfileDao','dao_sync.proto'],schema[writer].parent,input=payload)
            decoded=checked(['protoc','--proto_path=.', '--decode=roost.dao.sync.SyncProfileDao','dao_sync.proto'],schema[reader].parent,input=data)
            print(writer+' -> '+reader, ' '.join(decoded.decode().split()))
