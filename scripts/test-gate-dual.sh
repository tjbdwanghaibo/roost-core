#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
build_root="${ROOST_DUAL_BUILD_DIR:-$repo_root/artifacts/gate-dual}"
mkdir -p "$build_root"
build_root="$(cd "$build_root" && pwd)"
cd "$repo_root"
cmake -S client/cpp -B "$build_root/native" -DROOST_WITH_QUIC=OFF -DROOST_BUILD_TESTS=ON -DROOST_PROTOBUF_TESTS=ON -DBUILD_SHARED_LIBS=ON -DCMAKE_BUILD_TYPE=RelWithDebInfo
cmake --build "$build_root/native" --parallel "${ROOST_BUILD_JOBS:-4}"
dotnet build client/dotnet/Roost.Client.Dual.Tests/Roost.Client.Dual.Tests.csproj -c Release -o "$build_root/dotnet" -v quiet
dotnet build client/cpp/tests/managed/NativeInterop.csproj -c Release -o "$build_root/managed-native" -v quiet
case "$(uname -s)" in
  Darwin) library="$build_root/native/libroost_client.dylib" ;;
  Linux) library="$build_root/native/libroost_client.so" ;;
  *) echo "This acceptance script supports macOS and Linux." >&2; exit 2 ;;
esac
cp "$library" "$build_root/dotnet/"
cp "$library" "$build_root/managed-native/"
export ROOST_DUAL_NATIVE="$build_root/native/roost_native_dual"
export ROOST_DUAL_DOTNET="$build_root/dotnet/Roost.Client.Dual.Tests.dll"
export ROOST_DUAL_NATIVE_GAME="$build_root/native/roost_native_game"
export ROOST_DUAL_UNITY_GAME="$build_root/managed-native/NativeInterop.dll"
test -x "$ROOST_DUAL_NATIVE_GAME"
test -f "$ROOST_DUAL_UNITY_GAME"
test -x "$ROOST_DUAL_NATIVE"
test -f "$ROOST_DUAL_DOTNET"
ctest --test-dir "$build_root/native" --output-on-failure
go test -race ./infra/network/dualconn -count=1 -timeout=120s -v
go test -race ./infra/network/gateway -run '^TestDualGate' -count=1 -timeout=120s -v
go test -race ./robot/transport -run 'Dual' -count=1 -timeout=120s -v
printf '%s\n' 'Gate dual transport acceptance passed: Go, native and C#; TCP, UDP and hybrid.'
