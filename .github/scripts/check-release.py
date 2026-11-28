import json
import re
import sys
import tarfile
from pathlib import Path


SOURCE_DIR = Path(__file__).resolve().parents[2]
RELEASE_FILES = {
    "LICENSE", "README.md", "README.ru.md", "THIRD_PARTY_NOTICES.txt",
    "config.example.json", "install.sh", "nx-addon.json",
}
ELF_MACHINES = {"amd64": 62, "arm64": 183}


def require(condition, message):
    if not condition:
        raise SystemExit(message)


def require_members(archive, expected):
    members = archive.getmembers()
    require(
        len(members) == len(expected)
        and {member.name for member in members} == expected
        and all(member.isfile() and member.size > 0 for member in members),
        f"Unexpected archive members: {[member.name for member in members]}",
    )


def check_executable(archive, name, arch):
    member = archive.getmember(name)
    require(member.mode & 0o111, f"{name}: executable permissions missing")
    with archive.extractfile(member) as binary:
        header = binary.read(20)
    require(
        # The ELF identification bytes specify a 64-bit little-endian file.
        len(header) == 20
        and header.startswith(b"\x7fELF\x02\x01")
        and int.from_bytes(header[18:20], "little") == ELF_MACHINES[arch],
        f"{name}: expected an ELF binary for Linux {arch}",
    )


def main(release):
    manifest = json.loads((SOURCE_DIR / "nx-addon.json").read_text(encoding="utf-8"))
    archives = {f"linux-{arch}": f"telemt-web-linux-{arch}.tar.gz" for arch in ELF_MACHINES}
    require(manifest["install"]["binary"] == archives, "NX manifest archive names differ")
    require(release.name == f"v{manifest['version']}", "Release directory version differs from manifest")
    assets = RELEASE_FILES | set(archives.values())
    require(
        {path.name for path in release.iterdir()} == assets | {"SHA256SUMS"},
        "Unexpected release assets",
    )
    sums = (release / "SHA256SUMS").read_text(encoding="utf-8").splitlines()
    require(
        len(sums) == len(assets) and {line.partition("  ")[2] for line in sums} == assets,
        "SHA256SUMS must list each release asset exactly once",
    )

    for name in sorted(RELEASE_FILES):
        require(
            (release / name).read_bytes() == (SOURCE_DIR / name).read_bytes(),
            f"{name}: release asset differs from checked-out file",
        )

    installer = (SOURCE_DIR / "install.sh").read_text(encoding="utf-8")
    version_match = re.search(r'^TELEMT_VERSION = "([^"\n]+)"$', installer, re.MULTILINE)
    require(version_match, "Installer must declare the bundled Telemt version")
    bundled = f"telemt-{version_match.group(1)}.tar.gz"
    for arch in ELF_MACHINES:
        with tarfile.open(release / archives[f"linux-{arch}"], "r:gz") as archive:
            require_members(archive, {"telemt-web", bundled, "TELEMT-LICENSE.txt"})
            check_executable(archive, "telemt-web", arch)
            with archive.extractfile(bundled) as data, tarfile.open(fileobj=data, mode="r:gz") as upstream:
                require_members(upstream, {"telemt"})
                check_executable(upstream, "telemt", arch)
        print(f"Verified release layout and executable architecture for Linux {arch}")


if __name__ == "__main__":
    main(Path(sys.argv[1]))
