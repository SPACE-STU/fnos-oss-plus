#!/usr/bin/env bash
# Builds a parallel-test fnOS package with a distinct app id and gateway prefix
# so it can be installed alongside the upstream fnos-oss package.
set -euo pipefail
cd "$(dirname "$0")/.."
ROOT=$(pwd)
VERSION=1.0.44
APP=fnos-oss-lab
STAGE="$ROOT/dist/stage-lab"
rm -rf "$STAGE"
cp -R "$ROOT/pack" "$STAGE"

sed -i "s|^appname=fnos-oss$|appname=$APP|; s|^desktop_applaunchname=fnos-oss.main$|desktop_applaunchname=$APP.main|; s|^display_name=.*|display_name=轻量对象存储（测试版）|; s|^service_port=.*|service_port=19100|" "$STAGE/manifest"
sed -i "s|fnos-oss.main|$APP.main|g; s|/app/fnos-oss|/app/$APP|g" "$STAGE/app/ui/config" "$STAGE/cmd/main" "$STAGE/cmd/config_callback" "$STAGE/cmd/install_callback"
sed -i 's|"initValue": "9100"|"initValue": "19100"|' "$STAGE/wizard/install" "$STAGE/wizard/config"

CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath \
  -ldflags "-s -w -X fnososs/internal/version.Version=$VERSION" \
  -o "$STAGE/app/fnososs" ./cmd/ossd
chmod +x "$STAGE/app/fnososs"

FNPACK=${FNPACK:-/usr/local/bin/fnpack}
(cd "$ROOT/dist" && "$FNPACK" build --nosign --directory "$STAGE")
if [ -f "$ROOT/dist/fnos-oss-lab.fpk" ]; then mv -f "$ROOT/dist/fnos-oss-lab.fpk" "$ROOT/dist/fnos-oss-lab_${VERSION}_x86.fpk"; else mv -f "$ROOT/dist/fnos-oss.fpk" "$ROOT/dist/fnos-oss-lab_${VERSION}_x86.fpk"; fi
go run ./tools/fixfpk "$ROOT/dist/fnos-oss-lab_${VERSION}_x86.fpk"
echo "built $ROOT/dist/fnos-oss-lab_${VERSION}_x86.fpk"
