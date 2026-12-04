#!/usr/bin/env python3
"""Preserve paired component evidence independently of any SLO verdict.
Run inside the existing serial lock, never concurrently with measurements.
"""
import argparse
import hashlib
import json
import pathlib
import tarfile


def sha(path):return hashlib.sha256(path.read_bytes()).hexdigest()
def load(path):return json.loads(path.read_text())
def dump(path,value):path.write_text(json.dumps(value,indent=2,sort_keys=True)+'\n')
def require(condition,message):
    if not condition:raise ValueError(message)


def main():
    parser=argparse.ArgumentParser(description=__doc__);parser.add_argument('root',type=pathlib.Path);parser.add_argument('--out',type=pathlib.Path,required=True);args=parser.parse_args()
    repo=pathlib.Path(__file__).resolve().parents[4];root=args.root.resolve();out=args.out.resolve()
    require(not out.exists(),'new component archive required')
    summary=load(root/'summary.json');metadata=load(root/'metadata.json');sources=load(root/'sources.sha256.json')
    require(summary['performance_accepted'] is False and summary['source_and_binary_verified'] and summary['semantic_boundaries_identical'],'wrong diagnostic status')
    for name,value in summary['files'].items():require(sha(root/name)==value,'changed component artifact: '+name)
    for name,value in sources.items():require(sha(repo/name)==value,'component input changed before archival: '+name)
    require([item['units'] for item in summary['comparisons']]==[16,64],'wrong component cases')
    for comparison in summary['comparisons']:
        units=comparison['units'];base=load(root/f'baseline{units}.json');cached=load(root/f'cached{units}.json')
        require(base['boundaries']==cached['boundaries'],'wire boundary mismatch')
        for kind,data in [('baseline',base),('cached',cached)]:
            rows=[r for r in data['samples'] if r['round']>20];saved=comparison['totals'][kind]
            require(len(rows)==saved['rounds']==(270 if units==16 else 135),'wrong component round count')
            values={k:dict(ms=sum(s[k]['ns'] for s in rows)/1e6,allocated_mib=sum(s[k]['alloc_bytes'] for s in rows)/1048576) for k in ['restore','advance','start','checkpoint']}
            require(values==saved['operation_totals'],'component operation totals mismatch')
            for label,field,keys in [('restore_plus_checkpoint_ms','ms',['restore','checkpoint']),('restore_plus_checkpoint_mib','allocated_mib',['restore','checkpoint']),('all_operations_ms','ms',list(values)),('all_operations_mib','allocated_mib',list(values))]:
                require(saved[label]==sum(values[k][field] for k in keys),'component total mismatch: '+label)
        for key,value in comparison['cached_over_baseline'].items():require(value==comparison['totals']['cached'][key]/comparison['totals']['baseline'][key],'component ratio mismatch')
    members={p.name:p for p in root.iterdir() if p.is_file()}
    members.update({'source/'+name:repo/name for name in sources})
    for name in ['archive_component.py','README.md']:members['verification/'+name]=pathlib.Path(__file__).parent/name
    out.mkdir(parents=True);dump(out/'summary.json',summary);dump(out/'metadata.json',metadata)
    artifact=out/'evidence.tar.gz';hashes={name:sha(path) for name,path in sorted(members.items())}
    with tarfile.open(artifact,'w:gz') as archive:
        for name,path in sorted(members.items()):archive.add(path,arcname=name)
    with tarfile.open(artifact,'r:gz') as archive:
        require(set(archive.getnames())==set(hashes),'component archive inventory mismatch')
        for name,value in hashes.items():require(hashlib.sha256(archive.extractfile(name).read()).hexdigest()==value,'component archive member mismatch')
    dump(out/'manifest.json',dict(performance_accepted=False,paired_cases=2,component_processes=4,archive_sha256=sha(artifact),archive_bytes=artifact.stat().st_size,members=hashes))
    print(json.dumps(dict(out=str(out),component_processes=4,wire_boundaries_identical=True,totals_recomputed=True,performance_accepted=False,archive_bytes=artifact.stat().st_size)),flush=True)


if __name__=='__main__':main()
