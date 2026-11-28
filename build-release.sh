#!/bin/sh
set -eu

cd -- "$(dirname -- "$0")"
go_command=${GO:-go}

if [ "$#" -ne 0 ]; then
    printf '%s\n' 'usage: build-release.sh' >&2
    exit 2
fi

version=$(python3 -c 'import json; print(json.load(open("nx-addon.json"))["version"])')
if ! printf '%s\n' "$version" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$'; then
    printf '%s\n' 'invalid release version' >&2
    exit 2
fi
mkdir -p dist
out="dist/v$version"
if [ -e "$out" ]; then
    printf '%s\n' "output already exists: $out" >&2
    exit 2
fi
stage=$(mktemp -d dist/.build.XXXXXXXX)
trap 'rm -rf "$stage"' EXIT
mkdir "$stage/bin" "$stage/release"
for arch in amd64 arm64; do
    CGO_ENABLED=0 GOOS=linux GOARCH="$arch" "$go_command" build \
        -trimpath -buildvcs=false -o "$stage/bin/telemt-web" .
    COPYFILE_DISABLE=1 tar --format=ustar -C "$stage/bin" \
        -czf "$stage/release/telemt-web-linux-$arch.tar.gz" telemt-web
done

cp install.sh nx-addon.json README.md README.ru.md config.example.json THIRD_PARTY_NOTICES.txt "$stage/release/"
if [ -f LICENSE ]; then
    cp LICENSE "$stage/release/"
fi
(
    cd "$stage/release"
    set -- README.md README.ru.md THIRD_PARTY_NOTICES.txt config.example.json install.sh nx-addon.json telemt-web-linux-*.tar.gz
    if [ -f LICENSE ]; then
        set -- LICENSE "$@"
    fi
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum "$@"
    else
        shasum -a 256 "$@"
    fi
) >"$stage/release/SHA256SUMS"
mv "$stage/release" "$out"
printf '%s\n' "$out"
