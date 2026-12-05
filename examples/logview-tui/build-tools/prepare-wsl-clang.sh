#!/bin/sh
set -eu

mkdir -p root
llvm=1:18.1.3-1ubuntu1
mingw=11.0.1-3build1
gcc=13.2.0-6ubuntu1+26.1

apt-get download \
  "clang-18=$llvm" "libclang-cpp18=$llvm" "libllvm18=$llvm" \
  "libclang1-18=$llvm" "libclang-common-18-dev=$llvm" "lld-18=$llvm" \
  "mingw-w64-x86-64-dev=$mingw" "mingw-w64-common=$mingw" \
  "gcc-mingw-w64-x86-64-posix=$gcc" "gcc-mingw-w64-x86-64-posix-runtime=$gcc"

for pkg in ./*.deb; do
  dpkg-deb -x "$pkg" root
done
