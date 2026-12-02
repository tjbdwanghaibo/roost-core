#!/usr/bin/env bash
set -euo pipefail

# Build before performance measurement, inside the dedicated VM.
repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
if [[ $(uname -s) != Linux ]] || ! grep -qx roost-dual-weaknet /etc/roost-dual-weaknet-profile 2>/dev/null; then
  echo 'build-linux-bench.sh requires the dedicated Linux weaknet VM' >&2
  exit 2
fi
go_bin=${NATIVE_GO_BIN:-go}
cd "$repo_root"
if [[ ! -f infra/physics/physx/lib/libroost_physx.so ]]; then
  echo 'Build Linux PhysX first with scripts/physics/build-native.sh.' >&2
  exit 2
fi
mkdir -p artifacts/gate-weaknet/bin
CGO_ENABLED=1 "$go_bin" build -tags physx \
  -o artifacts/gate-weaknet/bin/server-linux ./scripts/client/weaknet-bench
{
  uname -srm
  "$go_bin" version
  c++ --version
  sha256sum artifacts/gate-weaknet/bin/server-linux infra/physics/physx/lib/libroost_physx.so
} > artifacts/gate-weaknet/bin/server-linux-versions.txt
