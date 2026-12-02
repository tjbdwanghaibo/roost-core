#!/usr/bin/env bash
set -euo pipefail

# Run inside the dedicated Linux VM before freezing the benchmark binaries.
# This never overwrites server/client-linux or the retained before/ artifacts.
repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
if [[ $(uname -s) != Linux ]]; then
  echo 'build-native-bench.sh must run in the dedicated Linux VM' >&2
  exit 2
fi
go_bin=${NATIVE_GO_BIN:-go}
native_build="$repo_root/artifacts/gate-weaknet/bin/native-linux"
mkdir -p "$native_build"
cmake -S "$repo_root/client/cpp" -B "$native_build" \
  -DCMAKE_BUILD_TYPE=Release -DBUILD_SHARED_LIBS=ON -DROOST_BUILD_TESTS=OFF
cmake --build "$native_build" --parallel 4
cd "$repo_root"
CGO_ENABLED=1 "$go_bin" build -tags nativebench \
  -o artifacts/gate-weaknet/bin/client-native-linux ./scripts/client/weaknet-bench
{
  uname -srm
  "$go_bin" version
  cc --version
  c++ --version
  cmake --version
  sha256sum artifacts/gate-weaknet/bin/client-native-linux "$native_build/libroost_client.so"
} > "$native_build/build-versions.txt"
