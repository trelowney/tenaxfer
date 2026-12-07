#!/bin/sh
# appimage.sh <program> <out.AppImage> – Tenaxfer as one AppImage file (the program + its icon and desktop entry).
# It uses the system's GTK 3 and WebKitGTK 4.1 (every desktop distribution since 2022 has them).
set -eu
BIN=$1 OUT=$2
HERE=$(cd "$(dirname "$0")" && pwd)
ROOT=$(cd "$HERE/../.." && pwd)
T=$(mktemp -d)
TOOL="$T/appimagetool"
if [ -n "${APPIMAGETOOL:-}" ]; then cp "$APPIMAGETOOL" "$TOOL"; else
  curl -fsSL -o "$TOOL" https://github.com/AppImage/appimagetool/releases/download/1.9.1/appimagetool-x86_64.AppImage; fi
echo "ed4ce84f0d9caff66f50bcca6ff6f35aae54ce8135408b3fa33abfc3cb384eb0  $TOOL" | sha256sum -c --quiet
chmod +x "$TOOL"
# the AppImage runtime (what starts the program) pinned too – appimagetool would take the newest one
RT="$T/runtime"
if [ -n "${APPIMAGERUNTIME:-}" ]; then cp "$APPIMAGERUNTIME" "$RT"; else
  curl -fsSL -o "$RT" https://github.com/AppImage/type2-runtime/releases/download/20251108/runtime-x86_64; fi
echo "2fca8b443c92510f1483a883f60061ad09b46b978b2631c807cd873a47ec260d  $RT" | sha256sum -c --quiet
D="$T/Tenaxfer.AppDir"
mkdir -p "$D/usr/bin" "$D/usr/share/applications" "$D/usr/share/icons/hicolor/256x256/apps"
cp "$BIN" "$D/usr/bin/tenaxfer"
ln -s usr/bin/tenaxfer "$D/AppRun"
cat > "$D/tenaxfer.desktop" <<'DESK'
[Desktop Entry]
Type=Application
Name=Tenaxfer
GenericName=File transfer
Comment=SFTP, FTP, WebDAV, S3, cloud and Usenet client that resumes interrupted transfers
Exec=tenaxfer %F
Icon=tenaxfer
Categories=Network;FileTransfer;
MimeType=application/x-nzb;
Terminal=false
DESK
cp "$D/tenaxfer.desktop" "$D/usr/share/applications/"
convert "$ROOT/build/appicon.png" -resize 256x256 "$D/tenaxfer.png"
cp "$D/tenaxfer.png" "$D/usr/share/icons/hicolor/256x256/apps/tenaxfer.png"
ARCH=x86_64 APPIMAGE_EXTRACT_AND_RUN=1 "$TOOL" --no-appstream --runtime-file "$RT" "$D" "$OUT"
rm -rf "$T"
ls -l "$OUT"
