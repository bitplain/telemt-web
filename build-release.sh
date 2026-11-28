#!/bin/sh
set -eu

cd -- "$(dirname -- "$0")"
go_command=${GO:-go}
telemt_version=3.5.17
telemt_archive="telemt-$telemt_version.tar.gz"
telemt_commit=66708d2866f3f3a4541c4fa67984d408e71a8af4

sha256() {
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum "$@"
    else
        shasum -a 256 "$@"
    fi
}

fetch_telemt_file() {
    curl --fail --silent --show-error --location --proto '=https' \
        --max-time 180 --max-filesize 52428800 --output "$2" "$1"
    result=$(sha256 "$2")
    if [ "${result%% *}" != "$3" ]; then
        printf '%s\n' "checksum did not match: $1" >&2
        exit 1
    fi
}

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
fetch_telemt_file "https://raw.githubusercontent.com/telemt/telemt/$telemt_commit/LICENSE" \
    "$stage/bin/TELEMT-LICENSE.txt" c18e6fce5574fb3c5a19c38e2cc875e9101172c98a67aa1b87004752325994e1
for arch in amd64 arm64; do
    case "$arch" in
        amd64) telemt_machine=x86_64; telemt_sha=f1591635849e0aad31f147692b21726da2f49499aae3ece79f8760c92925133a ;;
        arm64) telemt_machine=aarch64; telemt_sha=c80b0159b41cf410b2a87cf62676d67a16a537bd7207602b60dd9ce56e14d1f6 ;;
    esac
    fetch_telemt_file "https://github.com/telemt/telemt/releases/download/$telemt_version/telemt-$telemt_machine-linux-musl.tar.gz" \
        "$stage/bin/$telemt_archive" "$telemt_sha"
    CGO_ENABLED=0 GOOS=linux GOARCH="$arch" "$go_command" build \
        -trimpath -buildvcs=false -o "$stage/bin/telemt-web" .
    COPYFILE_DISABLE=1 tar --format=ustar -C "$stage/bin" \
        -czf "$stage/release/telemt-web-linux-$arch.tar.gz" telemt-web "$telemt_archive" TELEMT-LICENSE.txt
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
    sha256 "$@"
) >"$stage/release/SHA256SUMS"
mv "$stage/release" "$out"
printf '%s\n' "$out"
