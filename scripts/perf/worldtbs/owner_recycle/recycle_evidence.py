"""Explicit evidence gates and local Go input closure for recycle diagnostics."""
import hashlib, json, pathlib, subprocess, tarfile, sys, importlib.util

def require(ok, message):
    if not ok:
        raise ValueError(message)

def require_unoptimized():
    if not __debug__ or sys.flags.optimize:
        raise RuntimeError('optimized Python is unsupported for evidence runners')

def sha(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()

def load(path):
    return json.loads(path.read_text())
INPUT_FIELDS = ['GoFiles', 'CgoFiles', 'CFiles', 'CXXFiles', 'MFiles', 'HFiles', 'FFiles', 'SFiles', 'SwigFiles', 'SwigCXXFiles', 'SysoFiles', 'TestGoFiles', 'XTestGoFiles', 'EmbedFiles', 'TestEmbedFiles', 'XTestEmbedFiles']

def build_info_dependency():
    """Return the actual dependency so archives can seal the same helper."""
    path = pathlib.Path(__file__).with_name('build_info.py')
    if not path.is_file():
        directory = pathlib.Path(__file__).resolve().parent
        if directory.name != 'owner_recycle' or directory.parent.name != 'worldtbs':
            raise ValueError('missing frozen build_info.py dependency')
        path = directory.parent / 'build_info.py'
    return path


def compare_build_info(actual, recorded, binary):
    """Use the bundled helper, or the explicit project layout, never a private path."""
    spec = importlib.util.spec_from_file_location('recycle_build_info', build_info_dependency())
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module.compare_build_info(actual, recorded, binary)


def local_inputs(repo, project, roots, tags, env):
    # Broad production snapshot plus actual local dependency inputs for both
    # build conditions. External toolchain/module-cache bytes are not archived;
    # Go build info and go.mod/go.sum retain their version provenance.
    source = {str(p.relative_to(repo)): sha(p) for root in roots for p in (repo / root).rglob('*') if p.is_file() and p.suffix in ['.go', '.tmpl', '.py', '.json', '.yaml', '.yml']}
    source.update({n: sha(repo / n) for n in ['go.mod', 'go.sum', 'scripts/perf/worldtbs/build_info.py']})
    generated = {str(p.relative_to(project)): sha(p) for p in project.rglob('*') if p.is_file()}
    for race in [False, True]:
        command = ['go', 'list', '-mod=readonly', '-deps', '-test', '-tags=' + tags, *(['-race'] if race else []), '-json', './game/handler']
        text = subprocess.check_output(command, cwd=project, env=env, text=True)
        decoder = json.JSONDecoder()
        position = 0
        while position < len(text):
            while position < len(text) and text[position].isspace():
                position += 1
            if position == len(text):
                break
            pkg, position = decoder.raw_decode(text, position)
            if not pkg.get('Dir'):
                continue
            for field in INPUT_FIELDS:
                for name in pkg.get(field, []):
                    path = (pathlib.Path(pkg['Dir']) / name).resolve()
                    if path.is_relative_to(project):
                        require(path.is_file(), 'missing local consumer input ' + str(path))
                        generated[str(path.relative_to(project))] = sha(path)
                    elif path.is_relative_to(repo):
                        require(path.is_file(), 'missing local repo input ' + str(path))
                        source[str(path.relative_to(repo))] = sha(path)
    return (source, generated)

def seal_files(root, labels):
    names = ['sources.sha256.json', 'generated.sha256.json', 'source-inputs.tar.gz', 'recycle-race.test', 'build-info.json', 'build.log', 'plan-test.log', 'results.json', 'verifier.sha256.json']
    names.extend(('verifier/' + n for n in load(root / 'verifier.sha256.json')))
    for label in labels:
        names.extend((label + '/' + n for n in ['process.log', 'recycle-observations.json', 'independent-check.json']))
        for epoch in range(1, 4):
            names.extend((f'{label}/epoch-{epoch}/' + n for n in ['checks.json', 'initial.json', 'authority.json', 'last-requests.json', 'main.json']))
    require(len(names) == len(set(names)), 'duplicate sealed evidence')
    return {n: sha(root / n) for n in sorted(names)}

def verify_seal(root, meta, labels):
    require('sealed_files_sha256' in meta, 'preflight was not sealed at completion')
    require(seal_files(root, labels) == meta['sealed_files_sha256'], 'preflight evidence/configuration/manifest/binary mix or mutation')
    source = load(root / 'sources.sha256.json')
    generated = load(root / 'generated.sha256.json')
    verifiers = load(root / 'verifier.sha256.json')
    require({'recycle_check.py', 'recycle_evidence.py', 'owner_open_check.py'} <= set(verifiers), 'incomplete frozen verifier dependency manifest')
    legacy = 'scripts/perf/worldtbs/owner_open/check.py'
    require(legacy in source and verifiers['owner_open_check.py'] == source[legacy], 'frozen verifier dependency differs from the production source snapshot')
    if 'build_info.py' in verifiers:
        require(verifiers['build_info.py'] == source.get('scripts/perf/worldtbs/build_info.py'), 'build-info helper differs from frozen source')
    wanted = {**{'repo/' + n: h for n, h in source.items()}, **{'consumer/' + n: h for n, h in generated.items()}, **{'verifier/' + n: h for n, h in verifiers.items()}}
    with tarfile.open(root / 'source-inputs.tar.gz', 'r:gz') as archive:
        archived = [m.name for m in archive.getmembers() if m.isfile() and m.name.startswith(('repo/', 'consumer/', 'verifier/'))]
        require(len(archived) == len(set(archived)) and set(archived) == set(wanted), 'frozen preflight archive/input/verifier manifest set mismatch')
        for name, expected in wanted.items():
            require(hashlib.sha256(archive.extractfile(name).read()).hexdigest() == expected, 'frozen preflight archive/input manifest hash mismatch: ' + name)
    return (source, generated)

def validate_case_identity(row, proof, label):
    profile, scope = label.split('_', 1)
    cfg = dict(profile=profile.upper(), scope=scope, stage='smoke', cycles=3)
    require(row['label'] == label and row['config'] == proof['config'] == cfg, 'mixed preflight configuration/label')
    require(row['pid'] == proof['pid'], 'mixed preflight process')
    require(row['functional_preflight_passed'] and row['independently_verified'] and proof['functional_verified'], 'incomplete preflight result')
    require(proof['separate_authorization_probes'] and (not proof['critical_path_sampling']) and (proof['forced_gc_delta'] == 0), 'unsupported preflight instrumentation/authorization')
