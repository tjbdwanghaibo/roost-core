"""Fresh offline binaries only. Dependencies are read from the installed toolchains/caches."""
import os
from pathlib import Path
import shutil
import subprocess

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
OLD = 'bd2c259b8efb0657db18a3b67c31e5dcaad591dc'


def build(w):
    feed = w/'feed'; feed.mkdir()
    tmp = w/'tmp'; tmp.mkdir()
    env = dict(os.environ, TMPDIR=str(tmp), GOCACHE=str(w/'gocache'), GOTELEMETRY='off',
               GOPROXY='off', GOSUMDB='off', GOFLAGS='-mod=readonly -p=4', GOWORK='off', GOTOOLCHAIN='local',
               DOTNET_CLI_HOME=str(w/'dotnet-home'), NUGET_PACKAGES=str(w/'packages'),
               DOTNET_CLI_TELEMETRY_OPTOUT='1', DOTNET_CLI_WORKLOAD_UPDATE_NOTIFY_DISABLE='true',
               DOTNET_NOLOGO='1', MSBUILDDISABLENODEREUSE='1')

    def run(*cmd, cwd=ROOT):
        subprocess.run(cmd, cwd=cwd, env=env, check=True, timeout=240)

    for f in ('server', 'gopeer', 'optin'):
        shutil.copyfile(HERE/(f+'.go.txt'), w/(f+'.go'))
    run('go', 'build', '-o', w/'server', w/'server.go')
    run('go', 'build', '-o', w/'host', w/'gopeer.go', w/'optin.go')

    # A separate module, including its original manifest. No replace to the current client/wire.
    legacy = w/'baseline'; legacy.mkdir()
    def git(*args): return subprocess.check_output(['git', *args], cwd=ROOT, env=env)
    paths = git('ls-tree', '-r', '--name-only', OLD, 'client/relay', 'client/wire').decode().splitlines()
    sources = [p for p in paths if p.count('/') == 2 and p.endswith('.go') and not p.endswith('_test.go')]
    for f in [*sources, 'go.mod', 'go.sum']:
        path = legacy/f; path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(git('show', OLD+':'+f))
    shutil.copyfile(w/'gopeer.go', legacy/'main.go'); run('go','build','-o',w/'old','.',cwd=legacy)

    ts = ROOT/'client/ts'
    deps = Path(os.environ.get('ROOST_TS_NODE_MODULES', ts/'node_modules')).resolve()
    tsc = deps/'typescript/bin/tsc'
    (w/'package.json').write_text('{"type":"module"}\n')
    run('node', tsc, '-p', ts/'tsconfig.json', '--outDir', w/'ts')
    shutil.copyfile(HERE/'probe.mts', w/'probe.mts')
    run('node', tsc, '--target','ES2022','--module','NodeNext','--strict','--types','node',
        '--typeRoots', deps/'@types', w/'probe.mts')

    actual = w/'actual/client/dotnet/Roost.Client.Relay'; actual.mkdir(parents=True)
    cs = w/'cs'; cs.mkdir()
    for p in (ROOT/'client/dotnet/Roost.Client.Relay').iterdir():
        if p.suffix in ('.cs','.csproj'): shutil.copyfile(p,actual/p.name)
    shutil.copyfile(HERE/'Program.cs',cs/'Program.cs')
    shutil.copyfile(ROOT/'internal/relaydeliveryinterop/Probe.csproj',cs/'Probe.csproj')
    packages = Path(os.environ.get('NUGET_PACKAGES') or Path.home()/'.nuget/packages')
    for nupkg in (packages/'netstandard.library.ref').glob('*/*.nupkg'): shutil.copyfile(nupkg,feed/nupkg.name)
    run('dotnet','build',cs/'Probe.csproj','--disable-build-servers','--artifacts-path',w/'dotnet-out',
        '-p:RoostRoot='+str(w/'actual'),'-p:NuGetAudit=false','--source',feed,'--nologo')
    return w/'dotnet-out/bin/Probe/debug/Probe.dll'
