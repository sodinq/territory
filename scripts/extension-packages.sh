#!/usr/bin/env bash
# Build the extension packages from the example manifests:
#
#   dist/extensions/<id>/<version>/extension.hcl
#   dist/extensions/<id>/<version>/<entrypoint>
#
# Each directory is what `trctl extension install <id> --source <dir>` uploads.
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
out="${1:-$root/dist/extensions}"
cd "$root"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

go build -o "$tmp/territory-runtime" ./cmd/territory-runtime
go build -o "$tmp/territory-extension-proxygroup" ./cmd/territory-extension-proxygroup

# Windows executables need their .exe suffix; the manifest entrypoint stays
# platform-neutral and the host resolves <entrypoint>.exe on Windows.
suffix=""
case "$(uname -s 2>/dev/null || echo unknown)" in
  MINGW*|MSYS*|CYGWIN*) suffix=".exe" ;;
esac

package() {
  manifest="$1"
  binary="$2"
  id="$(sed -n 's/^extension "\(.*\)".*/\1/p' "$manifest" | head -n1)"
  version="$(sed -n 's/^[[:space:]]*version[[:space:]]*=[[:space:]]*"\([^"]*\)".*/\1/p' "$manifest" | head -n1)"
  entrypoint="$(sed -n 's/^[[:space:]]*entrypoint[[:space:]]*=[[:space:]]*"\([^"]*\)".*/\1/p' "$manifest" | head -n1)"
  if [ -z "$id" ] || [ -z "$version" ] || [ -z "$entrypoint" ]; then
    echo "extension-packages: could not read id, version or entrypoint from $manifest" >&2
    exit 1
  fi
  dir="$out/$id/$version"
  rm -rf "$dir"
  mkdir -p "$dir"
  cp "$manifest" "$dir/extension.hcl"
  cp "$binary" "$dir/$entrypoint$suffix"
  chmod 0755 "$dir/$entrypoint$suffix"
  echo "packaged $id $version -> $dir"
}

package "$root/examples/extension-paper.hcl" "$tmp/territory-runtime"
package "$root/examples/extension-vanilla.hcl" "$tmp/territory-runtime"
package "$root/examples/extension-velocity.hcl" "$tmp/territory-runtime"
package "$root/examples/extension-proxygroup.hcl" "$tmp/territory-extension-proxygroup"
