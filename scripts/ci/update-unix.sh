#!/bin/sh
# update-unix.sh <old program> <new program> <new version> <out> – the in-app update end to end on Linux (AppImage)
# and macOS (Tenaxfer.app, zipped): a local "release" with the new one, the old one started, the update clicked
# in its window; afterwards the new one runs from the same place and the old one is gone.
# Linux: programs = AppImages (uitest builds). macOS: programs = Tenaxfer.app folders (uitest builds).
set -eu
OLD=$1 NEW=$2 NEWV=$3
OUT=$(mkdir -p "$4" && cd "$4" && pwd)
HERE=$(cd "$(dirname "$0")" && pwd)
W=$(mktemp -d)
export HOME="$W/home"
unset XDG_CONFIG_HOME XDG_DATA_HOME XDG_CACHE_HOME XDG_STATE_HOME # all of the app's folders in that home (CI runners set them)
mkdir -p "$HOME" "$W/rel" "$W/apps"
if [ "$(uname)" = Darwin ]; then
  CFG="$HOME/Library/Application Support/Tenaxfer"
  ditto -c -k --keepParent "$NEW" "$W/rel/new.zip"; ASSET="$W/rel/new.zip"; KEY=mac
  ditto "$OLD" "$W/apps/Tenaxfer.app"; TARGET="$W/apps/Tenaxfer.app"; RUN="$TARGET/Contents/MacOS/Tenaxfer"
else
  CFG="$HOME/.config/Tenaxfer"
  cp "$NEW" "$W/rel/new.AppImage"; ASSET="$W/rel/new.AppImage"; KEY=linux
  cp "$OLD" "$W/apps/Tenaxfer.AppImage"; chmod +x "$W/apps/Tenaxfer.AppImage"; TARGET="$W/apps/Tenaxfer.AppImage"; RUN="$TARGET"
  export APPIMAGE_EXTRACT_AND_RUN=1 # no FUSE needed in the test
fi
mkdir -p "$CFG"
printf '{"lang":"cs"}' > "$CFG/settings.json" # update check on (the default)
SHA=$(shasum -a 256 "$ASSET" 2>/dev/null | cut -d' ' -f1 || sha256sum "$ASSET" | cut -d' ' -f1)
SIZE=$(wc -c < "$ASSET" | tr -d ' ')
PORT=$(python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])')
printf '{"version":"%s","notes":"**Test**\\n- the update test","%s":{"url":"http://127.0.0.1:%s/%s","sha256":"%s","size":%s}}' \
  "$NEWV" "$KEY" "$PORT" "$(basename "$ASSET")" "$SHA" "$SIZE" > "$W/rel/latest.json"
[ "$KEY" = linux ] || true
(cd "$W/rel" && python3 -m http.server "$PORT" --bind 127.0.0.1 >/dev/null 2>&1 &)
sleep 1
rm -f "$OUT/uitest.txt"
export TENAXFER_UPDATE_URL="http://127.0.0.1:$PORT/latest.json" TENAXFER_UITEST="$HERE/uitest-update.js" TENAXFER_UITEST_OUT="$OUT"
export TENAXFER_UITEST_VARS="{\"newVersion\":\"$NEWV\"}"
"$RUN" > "$OUT/update-old.txt" 2>&1 &
if [ "$KEY" = mac ]; then
  # the new version is started by macOS ("open") without this test's settings: it logs into the runner's real home
  for i in $(seq 120); do grep -q "update: .* restarting" "$CFG/tenaxfer.log" 2>/dev/null && break; sleep 1; done
  REALCFG="$(eval echo ~"$(id -un)")/Library/Application Support/Tenaxfer"
  for i in $(seq 60); do grep -q "=== Tenaxfer $NEWV start" "$REALCFG/tenaxfer.log" 2>/dev/null && break; sleep 1; done
  cat "$OUT/uitest.txt" 2>/dev/null || true
  grep "update:" "$CFG/tenaxfer.log" || true
  grep -q "=== Tenaxfer $NEWV start" "$REALCFG/tenaxfer.log" || { echo "the new version did not start"; exit 1; }
  echo "PASS the new version $NEWV started from $TARGET"
  sleep 5; pkill -f "$TARGET/Contents/MacOS/Tenaxfer" || true
  [ -e "$W/apps/.Tenaxfer-old.app" ] && { echo "FAIL the old app was not removed"; exit 1; }
  NEWBIN=$(shasum -a 256 "$NEW/Contents/MacOS/Tenaxfer" | cut -d' ' -f1)
  GOT=$(shasum -a 256 "$TARGET/Contents/MacOS/Tenaxfer" | cut -d' ' -f1)
  [ "$NEWBIN" = "$GOT" ] || { echo "FAIL the app was not replaced"; exit 1; }
  echo "PASS the app was replaced in place, the old one removed"
  exit 0
fi
for i in $(seq 240); do grep -qx DONE "$OUT/uitest.txt" 2>/dev/null && break; sleep 1; done
sleep 2
cat "$OUT/uitest.txt" 2>/dev/null || true
grep "update:" "$CFG/tenaxfer.log" || true
pkill -f "$TARGET" 2>/dev/null || true
grep -q "^PASS the new version $NEWV runs" "$OUT/uitest.txt" || { echo "FAIL the new version did not start"; exit 1; }
[ "$(sha256sum "$TARGET" | cut -d' ' -f1)" = "$SHA" ] || { echo "FAIL the AppImage was not replaced"; exit 1; }
[ ! -e "$TARGET.old" ] || { echo "FAIL the old AppImage was not removed"; exit 1; }
echo "PASS the AppImage was replaced in place, the old one removed"
