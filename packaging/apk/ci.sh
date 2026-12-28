#!/usr/bin/env bash
# The one-time signing key is kept outside the checkout and build artifacts.
set -euo pipefail
VERSION=${VERSION:-$(cat VERSION)}
export VERSION
test -f "dist/dj4g-agent_${VERSION}_aarch64_cortex-a53.ipk"
keydir=$(mktemp -d "$RUNNER_TEMP/apk-sign.XXXXXX")
trap 'rm -rf "$keydir"' EXIT
openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 -out "$keydir/key.pem"
openssl pkey -in "$keydir/key.pem" -pubout -out dist/dj4g-agent-apk.pem
docker run --rm --network none -v "$PWD/dist:/out" -v "$PWD/packaging/apk:/scripts:ro" \
  -v "$keydir:/keys:ro" -e VERSION -e OUT=/out -e APK_SIGN_KEY=/keys/key.pem alpine:3.23 \
  sh -ec 'sh /scripts/build-apk.sh; APK_PROFILE=q2 sh /scripts/build-apk.sh; mkdir /verify; cp /out/dj4g-agent-apk.pem /verify/; apk --no-network --keys-dir /verify verify /out/*.apk
    mkdir /check
    apk --no-network --keys-dir /verify extract --destination /check /out/dj4g-agent-$VERSION.apk
    mkdir /q2
    apk --no-network --keys-dir /verify extract --destination /q2 /out/dj4g-agent-q2-$VERSION.apk
    test -f /q2/opt/qdc507-tools/assets/qdc507_voice.ko
    test ! -L /q2/opt/airsim/bin/aplay
    cmp /q2/usr/bin/DJ4G-Agent /check/usr/bin/DJ4G-Agent
    cd /check
    cmp usr/bin/DJ4G-Agent usr/libexec/airsim-agent.bin
    test "$(cat usr/libexec/airsim-agent.version)" = "$VERSION"
    test -x usr/bin/airsim-webphone
    test -x usr/libexec/airsim-vendor-check
    test "$(readlink usr/libexec/hideck/adb)" = /usr/bin/adb
    test ! -e opt/qdc507-tools/assets/qdc507_voice.ko
    test ! -e etc/airsim/webphone-origin
    test ! -e etc/airsim/call-volume.json'
