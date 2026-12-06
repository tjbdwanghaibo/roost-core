#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
build_root="${ROOST_QUIC_BUILD_DIR:-$repo_root/artifacts/gate-quic}"
mkdir -p "$build_root"
build_root="$(cd "$build_root" && pwd)"
cd "$repo_root"
case "$(uname -s)" in
  Darwin) library=libroost_client.dylib ;;
  Linux) library=libroost_client.so ;;
  *) echo "This acceptance script supports macOS and Linux." >&2; exit 2 ;;
esac
cmake -S client/cpp -B "$build_root/native" -DROOST_WITH_QUIC=ON -DROOST_BUILD_TESTS=ON -DBUILD_SHARED_LIBS=ON -DCMAKE_BUILD_TYPE=RelWithDebInfo
cmake --build "$build_root/native" --parallel "${ROOST_BUILD_JOBS:-4}"
dotnet build client/dotnet/Roost.Client.Dual.Tests/Roost.Client.Dual.Tests.csproj -c Release -o "$build_root/dotnet" -v quiet
dotnet build client/cpp/tests/managed/NativeInterop.csproj -c Release -o "$build_root/unity" -v quiet
cp "$build_root/native/$library" "$build_root/dotnet/"
cp "$build_root/native/$library" "$build_root/unity/"
export ROOST_QUIC_NATIVE="$build_root/native/roost_native_dual"
export ROOST_QUIC_DOTNET="$build_root/dotnet/Roost.Client.Dual.Tests.dll"
export ROOST_QUIC_UNITY="$build_root/unity/NativeInterop.dll"
go test -race ./infra/network/gateway -run '^TestQUICGateNativeAndDotnet$' -count=1 -timeout=150s -v
