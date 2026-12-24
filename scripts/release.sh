#!/bin/bash
set -euo pipefail

cd "$(dirname "$0")/.."
root=$PWD
go_bin=${GO:-go}
nsh_bin=${NSH:-nsh}
identity=${SIGN_IDENTITY:--}

if [[ $(uname -s) != Darwin ]]; then
    echo "make release requires macOS." >&2
    exit 1
fi

version=${VERSION:-$(plutil -extract version raw -o - app/nsh.json)}
version_pattern='^([0-9]+[.][0-9]+[.][0-9]+)(-[a-zA-Z0-9]+([.-][a-zA-Z0-9]+)*)?([+][a-zA-Z0-9]+([.-][a-zA-Z0-9]+)*)?$'
if [[ ! $version =~ $version_pattern ]]; then
    echo "VERSION must be a version such as 0.1.0 or 0.1.0-rc.1." >&2
    exit 1
fi
app_version=${BASH_REMATCH[1]}
host_arch=$(uname -m)
case "$host_arch" in
    arm64) arch=arm64 ;;
    x86_64) arch=amd64 ;;
    *) echo "Unsupported macOS architecture: $host_arch" >&2; exit 1 ;;
esac

if [[ ${SKIP_TESTS:-0} != 1 ]]; then
    (cd core && "$go_bin" test -race -count=1 ./... && "$go_bin" vet ./...)
    (cd app && "$nsh_bin" check)
fi

mkdir -p dist
work=$(mktemp -d "$root/dist/.release.XXXXXX")
cleanup() { rm -rf "$work"; }
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

mkdir -p "$work/app/sidecar" "$work/volume"
rsync -a --exclude=/.nsh --exclude=/target --exclude=.DS_Store app/ "$work/app/"
daemon="$work/app/sidecar/verge-tapd"
(cd core && CGO_ENABLED=0 GOOS=darwin GOARCH="$arch" "$go_bin" build -trimpath \
    -ldflags="-s -w -X main.version=$version" -o "$daemon" ./cmd/verge-tapd)
[[ $("$daemon" --version) == "verge-tapd $version" ]]

(
    cd "$work/app"
    # NSH preserves the asset path and signs nested programs before the app.
    if ! plutil -type macos nsh.json >/dev/null 2>&1; then
        plutil -insert macos -dictionary nsh.json
    fi
    if ! plutil -type macos.assets nsh.json >/dev/null 2>&1; then
        plutil -insert macos.assets -array nsh.json
    fi
    plutil -insert macos.assets -string sidecar/verge-tapd -append nsh.json
    plutil -convert json nsh.json
    args=(--target macos --arch "$host_arch" --app-version "$app_version" --sign "$identity" --out "$work/package")
    if [[ -f assets/icon.png ]]; then
        args+=(--icon assets/icon.png)
    fi
    "$nsh_bin" package "${args[@]}"
)
app="$work/package/Verge Tap.app"
bundled_daemon="$app/Contents/Resources/nsh/assets/sidecar/verge-tapd"
codesign --verify --deep --strict --verbose=2 "$app"
codesign --verify --strict "$bundled_daemon"
[[ $("$bundled_daemon" --version) == "verge-tapd $version" ]]

dmg="Verge-Tap-$version-darwin-$arch.dmg"
archive="verge-tapd-$version-darwin-$arch.tar.gz"
COPYFILE_DISABLE=1 tar -czf "$work/$archive" -C "$work/app/sidecar" verge-tapd -C "$root" README.md LICENSE
ditto "$app" "$work/volume/Verge Tap.app"
ln -s /Applications "$work/volume/Applications"
if ! hdiutil create -srcfolder "$work/volume" -volname "Verge Tap" -fs HFS+ -format UDZO -ov "$work/$dmg"; then
    echo "Retrying DMG creation without mounting an intermediate image." >&2
    hdiutil makehybrid -hfs -hfs-volume-name "Verge Tap" -o "$work/volume.dmg" "$work/volume"
    hdiutil convert "$work/volume.dmg" -format UDZO -ov -o "$work/$dmg"
fi
hdiutil verify "$work/$dmg"

mv -f "$work/$dmg" "$work/$archive" dist/
if [[ -d "dist/Verge Tap.app" ]]; then
    mv "dist/Verge Tap.app" "$work/previous.app"
fi
mv "$app" "dist/Verge Tap.app"
shopt -s nullglob
LC_ALL=C shasum -a 256 dist/*.dmg dist/*.tar.gz > "$work/SHA256SUMS.txt"
shasum -a 256 -c "$work/SHA256SUMS.txt"
mv -f "$work/SHA256SUMS.txt" dist/
printf "\nRelease artifacts:\n"
printf "  %s\n" "dist/Verge Tap.app" "dist/$dmg" "dist/$archive" dist/SHA256SUMS.txt
