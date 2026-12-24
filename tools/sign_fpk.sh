#!/usr/bin/env bash
# Signs an already-built fnos-oss .fpk with a developer key/certificate.
# Usage: SIGN_KEY=developer.key SIGN_CERT=developer.crt ./tools/sign_fpk.sh dist/fnos-oss_1.0.44_x86.fpk
# Or pass a glob: ./tools/sign_fpk.sh dist/fnos-oss_1.0.44_*.fpk
set -euo pipefail
cd "$(dirname "$0")/.."
if [ -z "${SIGN_KEY:-}" ] || [ -z "${SIGN_CERT:-}" ]; then
  echo "SIGN_KEY and SIGN_CERT are required (PEM RSA private key + certificate)." >&2
  exit 1
fi
if [ "$#" -lt 1 ]; then
  echo "usage: SIGN_KEY=... SIGN_CERT=... $0 <package.fpk>..." >&2
  exit 1
fi
for pkg in "$@"; do
  echo "==> signing $pkg"
  go run ./tools/fixfpk -key "$SIGN_KEY" -cert "$SIGN_CERT" "$pkg"
done
