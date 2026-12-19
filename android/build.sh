#!/usr/bin/env bash
# Builds the signed release APK into dist/kite.apk (in Docker: the bb-android-build image, nothing on the host).
# Bump KITE_VERSION_CODE for each build you install over an older one (publish.sh does it).
set -euo pipefail
cd "$(dirname "$0")"
: "${KITE_VERSION_CODE:=1}" "${KITE_VERSION_NAME:=0.1}"
if [ ! -f keystore/release.jks ]; then   # first build: make the signing key (back up keystore/!)
  mkdir -p keystore && chmod 700 keystore
  head -c 24 /dev/urandom | base64 | tr -d '/+=' > keystore/pass && chmod 600 keystore/pass
  docker run --rm -u "$(id -u):$(id -g)" -v "$PWD/keystore:/ks" bb-android-build keytool -genkeypair -keystore /ks/release.jks \
    -alias kite -keyalg RSA -keysize 3072 -validity 20000 -storepass "$(cat keystore/pass)" -keypass "$(cat keystore/pass)" \
    -dname "CN=kite, O=magickite" >/dev/null
  chmod 600 keystore/release.jks
fi
docker run --rm -u "$(id -u):$(id -g)" -e HOME=/tmp -e GRADLE_USER_HOME=/gradle \
  -e KITE_KS_PASS="$(cat keystore/pass)" -e KITE_VERSION_CODE -e KITE_VERSION_NAME \
  -v bb-android-gradle:/gradle -v "$PWD:/src" bb-android-build gradle --no-daemon -q assembleRelease
mkdir -p dist && cp app/build/outputs/apk/release/app-release.apk dist/kite.apk
echo "dist/kite.apk  $(du -h dist/kite.apk | cut -f1)  $(sha256sum dist/kite.apk | cut -c1-16)…"
