#!/usr/bin/env bash
# Builds the C++ interop harness against a prebuilt AdsLib.
#
# Prerequisite (one-time): build AdsLib itself with meson + ninja:
#   cd adslib && meson setup build && ninja -C build
#
# Then compile the harness with a plain compiler invocation — no meson
# involved. clang is the intended compiler: $CXX wins when set, otherwise
# build.sh uses clang++ when available and falls back to g++ with a warning
# until clang is installed. AdsLib should be rebuilt with the same compiler
# when switching (a g++-built libAdsLib.a links fine against a clang++-built
# harness on Linux, but rebuilding keeps one toolchain throughout).
set -euo pipefail
cd "$(dirname "$0")"

if [[ -n ${CXX:-} ]]; then
	: # explicit override wins
elif command -v clang++ >/dev/null 2>&1; then
	CXX=clang++
else
	CXX=g++
	echo "warning: clang++ not found; building with g++ (install clang for the intended toolchain)" >&2
fi

if [[ ! -f adslib/build/libAdsLib.a ]]; then
	echo "adslib/build/libAdsLib.a not found." >&2
	echo "Build AdsLib first (one-time):" >&2
	echo "  cd adslib && meson setup build && ninja -C build" >&2
	exit 1
fi

mkdir -p build
"$CXX" -std=gnu++17 -O2 -Wall -Wextra -Werror \
	-I adslib/AdsLib \
	harness.cpp adslib/build/libAdsLib.a \
	-pthread -o build/harness
echo "built $(pwd)/build/harness"