#!/bin/sh
# Installs the desktop app, and the top-bar extension on GNOME.
set -eu
cd "$(dirname "$0")"
command -v parec >/dev/null || { echo "Install pulseaudio-utils first."; exit 1; }
command -v go >/dev/null || { echo "Install Go 1.23 or newer first."; exit 1; }
if command -v gnome-extensions >/dev/null; then
  command -v npm >/dev/null || { echo "Install Node.js and npm first, to build the GNOME extension."; exit 1; }
  # Build before touching anything installed, so a failure changes nothing.
  npm ci --no-fund --no-audit
  npm run build:extension
fi
go install ./cmd/okyeame
echo "Installed to $(go env GOPATH)/bin/okyeame"
if command -v gnome-extensions >/dev/null; then
  base="$HOME/.local/share/gnome-shell/extensions"
  # Remove the earlier copy so the top bar does not show two icons.
  gnome-extensions disable okyeame@okyeame.local 2>/dev/null || true
  rm -rf "$base/okyeame@okyeame.local"
  dir="$base/okyeame@kojoarhinful.github.io"
  mkdir -p "$dir" && cp -R extension/dist/. "$dir/"
  echo "Log out and in, then run: gnome-extensions enable okyeame@kojoarhinful.github.io"
fi
