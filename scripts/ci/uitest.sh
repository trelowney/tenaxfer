#!/bin/sh
# uitest.sh <program> <output folder> – clicks through the real window of a "-tags uitest" build (needs a screen:
# Xvfb on Linux, the logged-in desktop on macOS). Test files in a fresh home; Czech UI; results + screenshots
# in the output folder. Exit 0 = every check passed.
set -eu
BIN=$1
OUT=$(mkdir -p "$2" && cd "$2" && pwd)
HERE=$(cd "$(dirname "$0")" && pwd)
W=$(mktemp -d)
export HOME="$W/home"
unset XDG_CONFIG_HOME XDG_DATA_HOME XDG_CACHE_HOME XDG_STATE_HOME # all of the app's folders in that home (CI runners set them)
mkdir -p "$HOME/tx" "$W/remote"
if [ "$(uname)" = Darwin ]; then CFG="$HOME/Library/Application Support/Tenaxfer"; else CFG="$HOME/.config/Tenaxfer"; fi
mkdir -p "$CFG"
printf 'hello from Tenaxfer\n' > "$HOME/tx/hello.txt"
printf 'delete me\n' > "$HOME/tx/del-me.txt"
head -c 3000000 /dev/urandom > "$W/remote/remote.bin"
printf '{"lang":"cs","noUpdateCheck":true}' > "$CFG/settings.json"
rm -f "$OUT/uitest.txt"
export TENAXFER_UITEST="$HERE/uitest.js" TENAXFER_UITEST_SFTP="$W/remote" TENAXFER_UITEST_OUT="$OUT"
export TENAXFER_UITEST_VARS="{\"local\":\"$HOME/tx\",\"helloSize\":20,\"remoteSize\":3000000}"
rc=0
"$BIN" > "$OUT/app-output.txt" 2>&1 || rc=$?
cp "$CFG/tenaxfer.log" "$OUT/tenaxfer.log" 2>/dev/null || true
echo "--- the app exited with $rc"
cat "$OUT/uitest.txt" 2>/dev/null || echo "no results"
grep -E "UI: (error|unhandled)" "$OUT/tenaxfer.log" && { echo "errors in the window"; exit 1; }
grep -qx "ALL PASS" "$OUT/uitest.txt"
