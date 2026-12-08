#!/bin/sh
set -eu
HERE=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
python3 "$HERE/scripts/check-develop-consistency.py"
AGENT_TREE=$(sh "$HERE/scripts/prepare-agent.sh")
AGENT_SOURCE=$AGENT_TREE/module/module-agent
PLUGIN_SOURCE=$(mktemp -d "$HERE/out/plugin-source.XXXXXX")
cp "$HERE/go.mod" "$HERE/go.sum" "$PLUGIN_SOURCE/"
cp -R "$HERE/cmd" "$HERE/internal" "$PLUGIN_SOURCE/"
python3 "$HERE/scripts/preserved-sources.py" plugin-vendor "$PLUGIN_SOURCE" --module "$PLUGIN_SOURCE"
# Dependency resolution must never silently reach upstream, even on a warm host.
export GOPROXY=off GOSUMDB=off GOTOOLCHAIN=local GOWORK=off
VERSION=$(cat "$HERE/VERSION")
mkdir -p "$HERE/out/linux-arm64"
# Nested worktrees can stamp the enclosing repository instead of this release;
# the isolated Agent also has a temporary baseline commit. Use explicit release
# versions and the accompanying committed source archive, not those VCS stamps.
(cd "$PLUGIN_SOURCE"; CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -mod=vendor -buildvcs=false -trimpath -ldflags="-s -w -X airsim.local/dj4g/internal/gatewayd.version=$VERSION" -o "$HERE/out/linux-arm64/airsim-mu300d" ./cmd/airsim-mu300d)
(cd "$AGENT_SOURCE"; CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -mod=vendor -buildvcs=false -trimpath -ldflags="-s -w -X main.agentVersion=0.4.7-mu300.$VERSION" -o "$HERE/out/linux-arm64/airsim-agent" .)
mkdir -p "$HERE/out/upstream-notices"
cp "$AGENT_TREE/LICENSE" "$AGENT_TREE/NOTICE" "$AGENT_TREE/THIRD_PARTY_NOTICES.md" "$HERE/out/upstream-notices/"
# Preserve licenses for the exact Go dependencies compiled into both executables.
for component in plugin agent; do
 case "$component" in
  plugin) vendor=$PLUGIN_SOURCE/vendor ;;
  agent) vendor=$AGENT_SOURCE/vendor ;;
 esac
 licenses=$HERE/out/dependency-licenses/$component
 mkdir -p "$licenses"
 cp "$vendor/modules.txt" "$licenses/modules.txt"
 find "$vendor" -type f \( -iname '*license*' -o -iname '*copying*' -o -iname '*notice*' -o -name PATENTS \) | while IFS= read -r file; do
  relative=${file#"$vendor"/}
  mkdir -p "$licenses/$(dirname "$relative")"
  cp "$file" "$licenses/$relative"
 done
done
# Homebrew 装的 Go 把 LICENSE 放在 Cellar 根目录，GOROOT 下的 libexec 里没有。
go_license="$(go env GOROOT)/LICENSE"
[ -f "$go_license" ] || go_license="$(dirname "$(go env GOROOT)")/LICENSE"
cp "$go_license" "$HERE/out/dependency-licenses/Go-LICENSE"
python3 "$HERE/scripts/check-develop-consistency.py" --binaries "$HERE/out/linux-arm64"
printf 'Built %s\n' "$HERE/out/linux-arm64"
