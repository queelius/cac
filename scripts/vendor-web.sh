#!/usr/bin/env bash
# Vendors pinned frontend libraries into internal/server/web/vendor so the
# Web UI works offline and never blocks on a third-party CDN.
#
# Re-run after bumping a version below:  make vendor-web
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
OUT="$ROOT/internal/server/web/vendor"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

# package@version  ->  files (relative to package root) copied flat into $OUT
declare -A FILES=(
  ["@xterm/xterm@5.5.0"]="lib/xterm.js css/xterm.css"
  ["@xterm/addon-fit@0.10.0"]="lib/addon-fit.js"
  ["@xterm/addon-web-links@0.11.0"]="lib/addon-web-links.js"
  ["@xterm/addon-webgl@0.18.0"]="lib/addon-webgl.js"
  ["marked@12.0.2"]="marked.min.js"
  ["katex@0.16.11"]="dist/katex.min.js dist/katex.min.css"
)

rm -rf "$OUT"
mkdir -p "$OUT/fonts" "$OUT/licenses"

for spec in "${!FILES[@]}"; do
  (cd "$TMP" && npm pack --silent "$spec" >/dev/null)
  tgz="$(ls -t "$TMP"/*.tgz | head -1)"
  dir="$TMP/x"
  rm -rf "$dir" && mkdir -p "$dir"
  tar -xzf "$tgz" -C "$dir"
  rm -f "$tgz"
  for f in ${FILES[$spec]}; do
    cp "$dir/package/$f" "$OUT/"
  done
  # Redistribution requires shipping each package's license text.
  pkg="${spec%@*}"
  lic="$(find "$dir/package" -maxdepth 1 -iname 'LICENSE*' | head -1)"
  if [[ -z "$lic" ]]; then
    echo "no LICENSE file in $spec" >&2
    exit 1
  fi
  cp "$lic" "$OUT/licenses/${pkg//\//_}.LICENSE"
  if [[ "$spec" == katex@* ]]; then
    # Browsers that run xterm.js all support woff2, which KaTeX lists first.
    cp "$dir/package/dist/fonts/"*.woff2 "$OUT/fonts/"
  fi
done

(cd "$OUT" && find . -type f ! -name SHA256SUMS -print0 | sort -z | xargs -0 sha256sum > SHA256SUMS)
{
  echo "Vendored by scripts/vendor-web.sh. Do not edit by hand."
  for spec in "${!FILES[@]}"; do echo "$spec"; done | sort
} > "$OUT/VERSIONS"
echo "vendored into $OUT"
