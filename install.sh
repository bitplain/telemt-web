#!/bin/sh
set -eu

# The tagged installer and the signed release asset must be identical.
repository='bitplain/telemt-web'
package_dir=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)

if [ "$(id -u)" != 0 ]; then
    printf '%s\n' 'install: run as root' >&2
    exit 1
fi
# NX can supply secrets as options. Keep them off the bootstrap and Python argv.
umask 077
options_file=$(mktemp)
trap 'rm -f "$options_file"' 0
trap 'exit 1' HUP INT TERM
if [ "$#" -gt 0 ]; then
    printf '%s\0' "$@" > "$options_file"
fi
exec 3<"$options_file"
rm -f "$options_file"
trap - 0 HUP INT TERM

exec sh -c '
    set -eu

    find_python() {
        for python in python3 /usr/bin/python3 python3.14 python3.13 python3.12 python3.11 python3.10 python3.9; do
            if command -v "$python" >/dev/null 2>&1 &&
                "$python" -c "import ssl, sys; raise SystemExit(sys.version_info < (3, 9))" 3<&- </dev/null >/dev/null 2>&1; then
                command -v "$python"
                return
            fi
        done
        return 1
    }

    install_python() (
        umask 022
        if command -v apt-get >/dev/null 2>&1; then
            export DEBIAN_FRONTEND=noninteractive
            apt-get update && apt-get install -y --no-install-recommends python3
        elif command -v dnf >/dev/null 2>&1; then
            dnf -y install python3
        else
            printf "%s\n" "install: Python 3.9 or newer is required; automatic installation needs apt-get or dnf" >&2
            return 1
        fi
    )

    if ! python=$(find_python); then
        if [ "$(uname -s)" != Linux ] || [ ! -d /run/systemd/system ]; then
            printf "%s\n" "install: Linux with a running systemd is required to install Python 3.9 or newer" >&2
            exit 1
        fi
        if ! install_python 3<&- </dev/null; then
            printf "%s\n" "install: could not install Python 3 from system repositories" >&2
            exit 1
        fi
        if ! python=$(find_python); then
            printf "%s\n" "install: system repositories did not provide Python 3.9 or newer with SSL support" >&2
            exit 1
        fi
    fi
    exec "$python" - "$1" "$2"
' telemt-web-bootstrap "$package_dir" "$repository" <<'PY'
import argparse
import base64
import binascii
import errno
import fcntl
import hashlib
import hmac
import http.client
import ipaddress
import json
import os
import re
import secrets
import shutil
import socket
import ssl
import stat
import subprocess
import sys
import tarfile
import tempfile
import time
from pathlib import Path
from typing import NamedTuple, Optional
from urllib.parse import urlsplit

SLUG = "telemt-web"
UNIT = "nx-addon-telemt-web.service"
UNIT_PATH = Path("/etc/systemd/system") / UNIT
INSTALL_DIR = Path("/opt/nx-addons") / SLUG
CURRENT = INSTALL_DIR / "current"
CONFIG_PATH = Path("/etc/nx-addon-telemt-web/config.json")
STATE_PATH = Path("/var/lib/nx-addon-telemt-web")
PROXY_UNIT = "nx-addon-telemt-web-proxy.service"
PROXY_UNIT_PATH = UNIT_PATH.with_name(PROXY_UNIT)
PROXY_STATE = STATE_PATH.with_name("nx-addon-telemt-web-proxy")
PROXY_CONFIG = "telemt.toml"
PROXY_SEED = "telemt-seed.toml"
PROXY_DECOY = "telemt-site"
DECOY_MARKER = "Site available"
TELEMT_VERSION = "3.5.17"
TELEMT_ARCHIVE = f"telemt-{TELEMT_VERSION}.tar.gz"
TELEMT_LICENSE = "TELEMT-LICENSE.txt"
PROXY_BINARY = f"managed-telemt-{TELEMT_VERSION}"
BINARY = "telemt-web"
TAG = re.compile(r"v[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?")
DIGEST = re.compile(r"[a-fA-F0-9]{64}")
RELEASE_PUBLIC_KEY = "FfNaXarNae8tKiVB6xLxezeoKVO4J9UdvSUr0vBjJZs="
PEM_LEAF = re.compile(r"-----BEGIN CERTIFICATE-----.*?-----END CERTIFICATE-----", re.DOTALL)
DEFAULT_PORT = 8090
DEFAULT_TELEMT_API = "http://127.0.0.1:9091"
OPTION_NAMES = {
    "public_url": "NX_OPT_PUBLIC_URL",
    "web_host": "NX_OPT_WEB_HOST",
    "telemt_api_url": "NX_OPT_TELEMT_API_URL",
    "listen": "NX_OPT_LISTEN",
    "port": "NX_OPT_PORT",
    "time_zone": "NX_OPT_TIME_ZONE",
    "https": "NX_OPT_HTTPS",
    "telemt_mode": "NX_OPT_TELEMT_MODE",
    "acme_email": "NX_OPT_ACME_EMAIL",
    "acme_terms": "NX_OPT_ACME_TERMS",
}
PROXY_OPTIONS = {"telemt_public_ip"}
PANEL_WIZARD_OPTIONS = {
    "panel_telemt_public_ip": "telemt_public_ip",
    "panel_telemt_api_url": "telemt_api_url",
    "panel_telemt_auth": "telemt_auth",
}
GENERATED_PROXY_OPTIONS = {"telemt_web_upstream"}
PRIVATE_ACME_OPTIONS = {"acme_directory"}
GITHUB_OPTIONS = {
    "github_client_id": "clientId",
    "github_client_secret": "clientSecret",
    "github_user_id": "allowedUserId",
}
LOGIN_OPTIONS = {"enable_password", "enable_github", "admin_username", "admin_password"}
LOGIN_SETTINGS = (LOGIN_OPTIONS - {"admin_password"}) | {"admin_password_hash", "github_oauth"}
UNIT_TEXT = f"""[Unit]
Description=Telemt WEB addon for NX Panel
After=network.target

[Service]
Type=simple
DynamicUser=yes
StateDirectory={STATE_PATH.name}
StateDirectoryMode=0700
EnvironmentFile={CURRENT}/runtime.env
LoadCredential=telemt_auth:{CURRENT}/credentials/telemt_auth
ExecStart={CURRENT}/{BINARY}
Restart=on-failure
RestartSec=3s
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
RestrictSUIDSGID=yes
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
CapabilityBoundingSet=
UMask=0077

[Install]
WantedBy=multi-user.target
"""
PROXY_UNIT_TEXT = f"""[Unit]
Description=Telemt proxy managed by the Telemt WEB addon
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
DynamicUser=yes
StateDirectory={PROXY_STATE.name}
StateDirectoryMode=0700
WorkingDirectory={PROXY_STATE}
LoadCredential=seed:{CURRENT}/{PROXY_SEED}
ExecStartPre=/bin/sh -eu -c 'if [ ! -f "$$STATE_DIRECTORY/{PROXY_CONFIG}" ]; then [ ! -e "$$STATE_DIRECTORY/.initialized" ]; install -m 0600 "$$CREDENTIALS_DIRECTORY/seed" "$$STATE_DIRECTORY/{PROXY_CONFIG}"; fi; touch "$$STATE_DIRECTORY/.initialized"'
ExecStart={CURRENT}/{PROXY_BINARY} {PROXY_CONFIG}
Restart=on-failure
RestartSec=3s
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
RestrictSUIDSGID=yes
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
CapabilityBoundingSet=
UMask=0077

[Install]
WantedBy=multi-user.target
"""


class InstallError(Exception):
    pass


class InstallArgumentParser(argparse.ArgumentParser):
    def error(self, message):
        # argparse can include an invalid argument's full value in its error.
        self.print_usage(sys.stderr)
        raise InstallError("invalid command-line options")


def checked_run(*args, **kwargs):
    if subprocess.run(args, **kwargs).returncode:
        raise InstallError(f"{Path(args[0]).name} {args[1]} failed")


def package_manager():
    if os.uname().sysname != "Linux" or not Path("/run/systemd/system").is_dir():
        raise InstallError("Linux with a running systemd is required to install dependencies")
    return next((manager for manager in ("apt-get", "dnf") if shutil.which(manager)), None)


apt_metadata_ready = False


def install_dependency(package, *additional):
    global apt_metadata_ready
    manager = package_manager()
    if manager is None:
        raise InstallError(f"{package} is required; automatic installation needs apt-get or dnf")
    try:
        if manager == "apt-get":
            env = {**os.environ, "DEBIAN_FRONTEND": "noninteractive"}
            if not apt_metadata_ready:
                checked_run(manager, "update", stdin=subprocess.DEVNULL, env=env, umask=0o022)
                apt_metadata_ready = True
            checked_run(manager, "install", "-y", "--no-install-recommends", *additional, package,
                        stdin=subprocess.DEVNULL, env=env, umask=0o022)
        else:
            checked_run(manager, "-y", "install", *additional, package, stdin=subprocess.DEVNULL, umask=0o022)
    except (InstallError, OSError) as error:
        raise InstallError(f"could not install {package} from system repositories: {error}") from None


def ensure_curl():
    if not shutil.which("curl"):
        install_dependency("curl", "ca-certificates")
    path = shutil.which("curl")
    if path is None:
        raise InstallError("system repositories did not provide curl")
    return path


def find_openssl():
    for command in ("openssl", "/usr/bin/openssl", "openssl3"):
        path = shutil.which(command)
        if path is None:
            continue
        try:
            version = subprocess.run([path, "version"], stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                                     stderr=subprocess.DEVNULL, text=True, timeout=10)
        except (OSError, subprocess.SubprocessError):
            continue
        match = re.match(r"OpenSSL ([0-9]+)\.", version.stdout)
        if version.returncode == 0 and match is not None and int(match[1]) >= 3:
            return path
    return None


def ensure_openssl():
    path = find_openssl()
    if path is None:
        install_dependency("openssl")
        path = find_openssl()
    if path is None:
        raise InstallError("system repositories did not provide OpenSSL 3 or newer to verify the release signature")
    return path


def private_json(path):
    with path.open("rb") as handle:
        st = os.fstat(handle.fileno())
        if st.st_uid != 0 or st.st_mode & 0o077 or not stat.S_ISREG(st.st_mode):
            raise InstallError("configuration must be a regular root-only file (mode 0600)")
        try:
            raw = handle.read(16385)
            if len(raw) > 16384:
                raise ValueError
            config = json.loads(raw)
        except (ValueError, UnicodeError):
            raise InstallError("configuration contains invalid JSON") from None
    if not isinstance(config, dict) or set(config) - set(OPTION_NAMES) - PROXY_OPTIONS - GENERATED_PROXY_OPTIONS - PRIVATE_ACME_OPTIONS - LOGIN_SETTINGS - {"admin_password", "telemt_auth"}:
        raise InstallError("configuration contains unknown fields")
    return config


def archive_digest(path):
    digest = hashlib.sha256()
    with path.open("rb") as handle:
        for block in iter(lambda: handle.read(1024 * 1024), b""):
            digest.update(block)
    return digest.hexdigest()


def read_checksums(contents, name):
    for line in contents.decode("utf-8").splitlines():
        fields = line.split()
        if len(fields) == 2 and fields[1].removeprefix("*") == name:
            return fields[0]
    raise InstallError("SHA256SUMS is missing the package checksum")


def download(url, target, limit):
    checked_run(ensure_curl(), "--fail", "--silent", "--show-error", "--location", "--proto", "=https",
                "--max-time", "180", "--max-filesize", str(limit), "--output", str(target), url)


def verified_checksum(sums, encoded_signature, name, stage):
    openssl = ensure_openssl()
    try:
        signature = base64.b64decode(encoded_signature.read_bytes().strip(), validate=True)
    except binascii.Error:
        raise InstallError("invalid release checksum signature") from None
    if len(signature) != 64:
        raise InstallError("invalid release checksum signature")
    key = stage / "release-key.der"
    # DER SubjectPublicKeyInfo for an Ed25519 public key (RFC 8410).
    key.write_bytes(bytes.fromhex("302a300506032b6570032100") + base64.b64decode(RELEASE_PUBLIC_KEY))
    payload = stage / "signed-checksums"
    checksums = sums.read_bytes()
    payload.write_bytes(b"nx-addon SHA256SUMS v1\n" + checksums)
    sig = stage / "release-signature"
    sig.write_bytes(signature)
    verified = subprocess.run(
        [openssl, "pkeyutl", "-verify", "-rawin", "-pubin", "-keyform", "DER",
         "-inkey", str(key), "-in", str(payload), "-sigfile", str(sig)],
        stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
    )
    if verified.returncode != 0:
        raise InstallError("release checksum signature did not match the developer key")
    return read_checksums(checksums, name)


def stage_package(args, base, repo, stage):
    arch = {"x86_64": "amd64", "aarch64": "arm64"}.get(os.uname().machine)
    if arch is None:
        raise InstallError("this architecture is unsupported")
    name = f"{BINARY}-linux-{arch}.tar.gz"
    local = base / name
    source = stage / "package.tar.gz"
    expected = args.sha256
    if args.binary_file:
        if not expected:
            raise InstallError("--binary-file requires --sha256")
        shutil.copyfile(args.binary_file, source)
    elif local.is_file():
        expected = expected or verified_checksum(base / "SHA256SUMS", base / "SHA256SUMS.sig", name, stage)
        shutil.copyfile(local, source)
    else:
        if not args.version:
            if expected:
                raise InstallError("specify --version when supplying a checksum for a GitHub download")
            latest = stage / "latest-release.json"
            download(f"https://api.github.com/repos/{repo}/releases/latest", latest, 1048576)
            tag = json.loads(latest.read_text()).get("tag_name")
            if not isinstance(tag, str) or not TAG.fullmatch(tag):
                raise InstallError("the latest GitHub release has an invalid version tag")
            args.version = tag
        release = f"https://github.com/{repo}/releases/download/{args.version}"
        if not expected:
            sums = stage / "SHA256SUMS"
            signature = stage / "SHA256SUMS.sig"
            download(f"{release}/SHA256SUMS", sums, 65536)
            download(f"{release}/SHA256SUMS.sig", signature, 1024)
            expected = verified_checksum(sums, signature, name, stage)
        download(f"{release}/{name}", source, 52428800)
    if not DIGEST.fullmatch(expected) or not hmac.compare_digest(archive_digest(source), expected.lower()):
        raise InstallError("binary package checksum did not match")
    remaining = {BINARY: 50 * 1024 * 1024, TELEMT_ARCHIVE: 50 * 1024 * 1024, TELEMT_LICENSE: 64 * 1024}
    with tarfile.open(source, "r:gz") as archive:
        for member in archive:
            limit = remaining.pop(member.name, 0)
            if not member.isfile() or not 0 < member.size <= limit:
                raise InstallError("unexpected file in binary package")
            with archive.extractfile(member) as data, (stage / member.name).open("wb") as output:
                shutil.copyfileobj(data, output)
    if remaining:
        raise InstallError("incomplete binary package; use the installer and archive from the same release")
    source.unlink()
    (stage / BINARY).chmod(0o755)


def read_options(config, options):
    github = config.get("github_oauth", {})
    if not isinstance(github, dict):
        raise InstallError("github_oauth must be an object")
    github = dict(github)
    panel_answers = {}
    for option in options:
        key, sep, value = option.partition("=")
        if not sep:
            raise InstallError("unknown or invalid installation option")
        if key == "github_user_id":
            if not re.fullmatch(r"[1-9][0-9]{0,18}", value) or int(value) > 9223372036854775807:
                raise InstallError("GitHub user ID must be a positive integer")
            github[GITHUB_OPTIONS[key]] = int(value)
        elif key in GITHUB_OPTIONS:
            github[GITHUB_OPTIONS[key]] = value
        elif key in PANEL_WIZARD_OPTIONS:
            panel_answers[PANEL_WIZARD_OPTIONS[key]] = value
        elif key in OPTION_NAMES or key in PROXY_OPTIONS or key in LOGIN_OPTIONS or key == "telemt_auth":
            config[key] = value
        else:
            raise InstallError("unknown or invalid installation option")
    config["github_oauth"] = github
    if config.get("https") == "panel":
        allowed = PROXY_OPTIONS if config.get("telemt_mode") == "new" else {"telemt_api_url", "telemt_auth"}
        for key in allowed & panel_answers.keys():
            if panel_answers[key]:
                config[key] = panel_answers[key]


def login_enabled(config, key, default):
    value = config.get(key, default)
    if type(value) is bool:
        return value
    if value in ("true", "false"):
        return value == "true"
    raise InstallError(f"{key} must be true or false")


def hash_admin_password(binary, password):
    if not isinstance(password, str):
        raise InstallError("admin_password must be a password string")
    hashed = subprocess.run(
        [str(binary), "hash-password"], input=password.encode("utf-8"), env={},
        stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, timeout=30,
    )
    digest = hashed.stdout.strip()
    if hashed.returncode != 0 or not re.fullmatch(rb"\$2[aby]\$[0-9]{2}\$[./A-Za-z0-9]{53}", digest):
        raise InstallError("could not hash admin_password; use at least 10 characters and at most 72 UTF-8 bytes")
    return digest.decode("ascii")


def configure_login(config, stage, cred_dir):
    password = config.pop("admin_password", None)
    local = login_enabled(config, "enable_password", password is not None or bool(config.get("admin_password_hash")))
    github = login_enabled(config, "enable_github", bool(config["github_oauth"]) or not local)
    if not local and not github:
        raise InstallError("enable at least one authentication method")
    config["enable_password"] = local
    config["enable_github"] = github
    if password is not None and not local:
        raise InstallError("admin_password requires enable_password=true")
    if local:
        if password is not None:
            config["admin_password_hash"] = hash_admin_password(stage / BINARY, password)
        digest = config.get("admin_password_hash")
        if not isinstance(digest, str) or not digest:
            raise InstallError("admin_password is required when enabling local sign-in")
        username = config.setdefault("admin_username", "admin")
        (cred_dir / "admin_password").write_text(
            json.dumps({"username": username, "passwordHash": digest}), encoding="utf-8"
        )
    if github:
        (cred_dir / "github_oauth").write_text(json.dumps(config["github_oauth"]), encoding="utf-8")
    return {"NX_OPT_ENABLE_PASSWORD": str(local).lower(), "NX_OPT_ENABLE_GITHUB": str(github).lower()}


def login_unit_text(env):
    credentials = [
        f"LoadCredential={name}:{CURRENT}/credentials/{name}\n"
        for option, name in (("NX_OPT_ENABLE_PASSWORD", "admin_password"), ("NX_OPT_ENABLE_GITHUB", "github_oauth"))
        if env[option] == "true"
    ]
    return UNIT_TEXT.replace("LoadCredential=telemt_auth:", "".join(credentials) + "LoadCredential=telemt_auth:", 1)


def binding(config):
    https = config.get("https", "off")
    if https not in ("panel", "acme-http", "off"):
        raise InstallError("https must be panel, acme-http, or off")
    default_listen = "127.0.0.1" if https == "off" else "0.0.0.0"
    raw_address = config.get("listen", default_listen)
    try:
        if not isinstance(raw_address, str) or "%" in raw_address:
            raise ValueError
        address = ipaddress.ip_address(raw_address)
    except ValueError:
        raise InstallError("listen must be an IP address without a port") from None
    if https == "off" and address not in (ipaddress.ip_address("127.0.0.1"), ipaddress.ip_address("::1")):
        raise InstallError("listen must be 127.0.0.1 or ::1 when https is off")
    port = str(config.get("port", DEFAULT_PORT))
    if not re.fullmatch(r"[0-9]{1,5}", port) or not 1024 <= int(port) <= 65535:
        raise InstallError("the addon port must be between 1024 and 65535")
    return str(address), int(port)


def bind_probe(address, port):
    family = socket.AF_INET6 if ":" in address else socket.AF_INET
    with socket.socket(family, socket.SOCK_STREAM) as server:
        server.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        server.bind((address, port))
        server.listen(1)
        return server.getsockname()[1]


def select_port(address, port, automatic, active_binding):
    if (address, port) == active_binding:
        return port
    try:
        return bind_probe(address, port)
    except OSError as error:
        if error.errno != errno.EADDRINUSE:
            raise InstallError(f"cannot listen on {address} port {port}: {error.strerror}") from None
    if automatic:
        return bind_probe(address, 0)
    raise InstallError(f"TCP port {port} on {address} is already in use; choose a different port")


def telemt_public_ip(value, host):
    if value is None or value == "":
        try:
            addresses = {item[4][0] for item in socket.getaddrinfo(host, 443, socket.AF_INET, socket.SOCK_STREAM)}
        except OSError:
            addresses = set()
        if len(addresses) != 1:
            raise InstallError("the Telegram WEB hostname needs exactly one IPv4 address or an explicit public IPv4")
        value = addresses.pop()
    try:
        if not isinstance(value, str):
            raise ValueError
        address = ipaddress.IPv4Address(value)
    except ValueError:
        raise InstallError("Telemt public address must be an IPv4 address") from None
    if address.is_unspecified or address.is_loopback or address.is_multicast or address.is_link_local or int(address) == 0xffffffff:
        raise InstallError("Telemt public address must identify a usable non-loopback IPv4 address")
    return str(address)


def managed_port(preferred, excluded):
    if preferred not in excluded:
        port = select_port("127.0.0.1", preferred, True, None)
        if port not in excluded:
            return port
    for _ in range(20):
        port = bind_probe("127.0.0.1", 0)
        if port not in excluded:
            return port
    raise InstallError("could not reserve distinct loopback ports for Telemt")


def configure_managed(config, old_config, was_active):
    public_url = config.get("public_url", "")
    admin_host = urlsplit(public_url).hostname if isinstance(public_url, str) else None
    host = config.get("web_host")
    if (
        not isinstance(host, str) or not 3 <= len(host) <= 253
        or not re.fullmatch(r"(?i)[a-z0-9-]+(?:\.[a-z0-9-]+)+", host)
    ):
        raise InstallError("new Telemt requires a Telegram WEB hostname without a scheme or port")
    host = config["web_host"] = host.lower()
    mode = config["https"]
    if mode not in ("panel", "acme-http") or not admin_host or admin_host == host:
        raise InstallError("new Telemt requires panel HTTPS or ACME HTTP-01 and separate admin and Telegram WEB hostnames")
    if config["port"] == 443:
        raise InstallError("new Telemt requires the admin to use a port other than TCP 443")
    for port in (443, 80) if mode == "acme-http" else (443,):
        if was_active and (port == 443 or (old_config and old_config.get("https") == "acme-http")):
            continue
        try:
            bind_probe("0.0.0.0", port)
        except OSError:
            purpose = "ACME HTTP-01 validation" if port == 80 else "the new Telegram WEB proxy"
            raise InstallError(f"TCP {port} is unavailable; {purpose} requires this port") from None

    if old_config is not None:
        if host != old_config["web_host"] or config.get("telemt_public_ip") not in (None, "", old_config["telemt_public_ip"]):
            raise InstallError("the hostname and IPv4 of an existing managed Telemt installation cannot be changed by an update")
        for key in ("telemt_public_ip", "telemt_api_url", "telemt_auth", "telemt_web_upstream"):
            config[key] = old_config[key]
        return

    config["telemt_public_ip"] = telemt_public_ip(config.get("telemt_public_ip"), host)
    excluded = {443, config["port"]}
    api_port = managed_port(9091, excluded)
    web_port = managed_port(18080, excluded | {api_port})
    config["telemt_api_url"] = f"http://127.0.0.1:{api_port}"
    config["telemt_web_upstream"] = f"http://127.0.0.1:{web_port}"
    config["telemt_auth"] = "Bearer " + secrets.token_urlsafe(32)


def configure_acme(config, managed):
    if config["https"] != "acme-http":
        for key in ("acme_email", "acme_terms", "acme_directory"):
            config.pop(key, None)
        return
    if not managed:
        raise InstallError("ACME HTTP-01 is available when installing a new Telemt")
    terms = config.get("acme_terms")
    if terms is not True and terms != "true":
        raise InstallError("ACME HTTP-01 requires explicit acceptance of the certificate authority's terms")
    config["acme_terms"] = "true"
    if config.get("acme_email") == "":
        config.pop("acme_email")
    if "acme_directory" in config:
        directory = config["acme_directory"]
        target = urlsplit(directory) if isinstance(directory, str) else None
        if target is None or target.scheme != "https" or not target.hostname or target.username or target.password or target.fragment:
            raise InstallError("private ACME directory must be an HTTPS URL without credentials or a fragment")


def stage_telemt(stage, old, config):
    seed = stage / PROXY_SEED
    if old is not None:
        shutil.copyfile(old / PROXY_SEED, seed)
    else:
        api_port = urlsplit(config["telemt_api_url"]).port
        web_port = urlsplit(config["telemt_web_upstream"]).port
        auth = json.dumps(config["telemt_auth"])
        host = json.dumps(config["web_host"])
        public_addr = json.dumps(f"{config['telemt_public_ip']}:443")
        first_secret = secrets.token_hex(16)
        seed.write_text(f"""[general]
use_middle_proxy = false

[general.modes]
classic = false
secure = true
tls = false

[general.links]
show = []

[server]
port = {web_port}

[server.api]
enabled = true
listen = "127.0.0.1:{api_port}"
whitelist = ["127.0.0.1/32"]
auth_header = {auth}
read_only = false

[[server.listeners]]
ip = "127.0.0.1"
port = {web_port}
transport = "web"
proxy_protocol = false
web_client_ip_source = "x_forwarded_for"
web_trusted_proxy_cidrs = ["127.0.0.1/32"]

[censorship]
mask = false
tls_emulation = false

[access.users]
nx-first-web = "{first_secret}"

[web]
enabled = true
carrier = "https"
carriers = false
carrier_learning = false

[[web.vhosts]]
host = {host}
public_addr = {public_addr}

[web.vhosts.decoy]
mode = "static_directory"
directory = "{INSTALL_DIR}/{PROXY_DECOY}"
index = "index.html"

[[web.vhosts.profiles]]
user = "nx-first-web"
secret_mode = "dd"
max_sessions = 8
max_streams = 512
max_streams_per_session = 64
""", encoding="utf-8")
    directory = stage / PROXY_DECOY
    directory.mkdir()
    directory.chmod(0o755)
    index = directory / "index.html"
    index.write_text(f"<!doctype html><html lang=\"en\"><meta charset=\"utf-8\"><title>{DECOY_MARKER}</title><h1>{DECOY_MARKER}</h1></html>\n", encoding="utf-8")
    index.chmod(0o644)
    binary = stage / PROXY_BINARY
    with tarfile.open(stage / TELEMT_ARCHIVE, "r:gz") as package:
        member = package.next()
        if member is None or member.name != "telemt" or not member.isfile() or not 0 < member.size <= 50 * 1024 * 1024:
            raise InstallError("expected a single binary in the bundled Telemt archive")
        with package.extractfile(member) as data, binary.open("wb") as output:
            shutil.copyfileobj(data, output)
        if package.next() is not None:
            raise InstallError("unexpected file in the bundled Telemt archive")
    binary.chmod(0o755)
    (stage / TELEMT_LICENSE).chmod(0o644)


def install_decoy(stage):
    pending = stage / PROXY_DECOY
    destination = INSTALL_DIR / PROXY_DECOY
    if destination.exists() or destination.is_symlink():
        if destination.is_symlink() or not destination.is_dir():
            raise InstallError("managed Telemt static site path must be a real directory")
        mode = destination.stat()
        if mode.st_uid != 0 or mode.st_mode & 0o022:
            raise InstallError("managed Telemt static site path must be protected and owned by root")
        shutil.rmtree(pending)
        return False
    pending.rename(destination)
    return True


def prepare_config(args, stage, old, was_active=False):
    old_config = private_json(old / "config.json") if old else None
    source = Path(args.config) if args.config else CONFIG_PATH
    if args.config:
        config = private_json(source)
    elif old_config is not None:
        config = dict(old_config)
    elif source.is_file():
        config = private_json(source)
    elif args.opt:
        config = {}
    else:
        raise InstallError(f"provide wizard options, {CONFIG_PATH}, or --config FILE")
    if old_config is not None:
        for key in LOGIN_SETTINGS.intersection(old_config):
            config.setdefault(key, old_config[key])
    read_options(config, args.opt)
    config.setdefault("https", "off")
    config.setdefault("telemt_api_url", DEFAULT_TELEMT_API)
    default_mode = "new" if config["https"] == "acme-http" else "existing"
    config.setdefault("telemt_mode", old_config.get("telemt_mode", "existing") if old_config else default_mode)
    if config["telemt_mode"] not in ("existing", "new"):
        raise InstallError("telemt_mode must be existing or new")
    if old_config is not None:
        if old_config.get("telemt_mode", "existing") != config["telemt_mode"]:
            raise InstallError("new Telemt requires a separate install; the mode of an installed addon cannot be changed")
        config.setdefault("port", old_config.get("port", DEFAULT_PORT))
    automatic = old is None and not args.claim_code and config["https"] == "off" and "port" not in config
    address, port = binding(config)
    active_binding = binding(old_config) if old_config is not None and was_active else None
    config["listen"] = address
    config["port"] = select_port(address, port, automatic, active_binding)
    managed = config["telemt_mode"] == "new"
    configure_acme(config, managed)
    if managed:
        configure_managed(config, old_config, was_active)
    elif PROXY_OPTIONS.intersection(config) or GENERATED_PROXY_OPTIONS.intersection(config):
        raise InstallError("managed Telemt settings require the new mode")

    env = runtime_options(config)
    if managed:
        env["NX_OPT_TELEMT_WEB_UPSTREAM"] = config["telemt_web_upstream"]
    if config["https"] == "acme-http" and "acme_directory" in config:
        env["NX_OPT_ACME_DIRECTORY"] = config["acme_directory"]
    registration = old / "registration.json" if old else None
    if registration and registration.is_file():
        env.update(json.loads(registration.read_text(encoding="utf-8")))
    if args.panel_url:
        env["NX_PANEL_URL"] = args.panel_url
    if args.claim_code:
        env["NX_CLAIM_CODE"] = args.claim_code
    if any(any(ord(char) < 32 for char in value) for value in env.values()):
        raise InstallError("invalid registration option")
    if config["https"] == "panel" and old is None and not (env.get("NX_PANEL_URL") and env.get("NX_CLAIM_CODE")):
        raise InstallError("https=panel requires the panel URL and claim code from the NX install wizard")
    cred_dir = stage / "credentials"
    cred_dir.mkdir(mode=0o700)
    env.update(configure_login(config, stage, cred_dir))
    token = config.get("telemt_auth")
    if not isinstance(token, str) or not token or any(ord(char) < 32 for char in token):
        raise InstallError("Telemt WEB needs the complete Authorization header in the Control API settings")
    (cred_dir / "telemt_auth").write_text(token + "\n", encoding="utf-8")
    (stage / "config.json").write_text(json.dumps(config), encoding="utf-8")
    (stage / "registration.json").write_text(json.dumps({key: env[key] for key in
        ("NX_PANEL_URL", "NX_CLAIM_CODE") if key in env}), encoding="utf-8")
    with (stage / "runtime.env").open("w", encoding="utf-8") as handle:
        for key, value in env.items():
            handle.write(f"{key}={json.dumps(value, ensure_ascii=False)}\n")
    checked_run(str(stage / BINARY), "check-config", env={
        **env, "CREDENTIALS_DIRECTORY": str(cred_dir)
    })
    return env


def runtime_options(config):
    env = {}
    for key, name in OPTION_NAMES.items():
        if key not in config:
            continue
        value = config[key]
        if key == "port" and type(value) is int:
            value = str(value)
        if not isinstance(value, str) or not value or any(ord(char) < 32 for char in value):
            raise InstallError(f"invalid option: {key}")
        env[name] = value
    return env


class LocalHTTPSProbe(http.client.HTTPSConnection):
    def __init__(self, address, public_host, port, context=None):
        self.probe_context = context or ssl.create_default_context()
        super().__init__(public_host, port, context=self.probe_context, timeout=2)
        self.probe_address = address

    def connect(self):
        stream = socket.create_connection((self.probe_address, self.port), self.timeout)
        try:
            self.sock = self.probe_context.wrap_socket(stream, server_hostname=self.host)
        except BaseException:
            stream.close()
            raise


class PanelCertProbe(LocalHTTPSProbe):
    def __init__(self, address, public_host, port):
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
        context.check_hostname = False
        # Local readiness requests have no credentials. Pin the leaf before HTTP.
        context.verify_mode = ssl.CERT_NONE
        super().__init__(address, public_host, port, context)

    def connect(self):
        with (STATE_PATH / "tls-panel/cert.pem").open(encoding="ascii") as handle:
            match = PEM_LEAF.search(handle.read(1 << 20))
        if match is None:
            raise OSError("panel certificate cache has no leaf")
        leaf = ssl.PEM_cert_to_DER_cert(match.group(0))
        super().connect()
        if not hmac.compare_digest(leaf, self.sock.getpeercert(binary_form=True) or b""):
            self.close()
            raise ssl.SSLError("local TLS certificate did not match the panel cache")


def probe(connection, path):
    try:
        connection.request("GET", path)
        response = connection.getresponse()
        return response.status, response.read(65537)
    finally:
        connection.close()


def ready(env, version):
    listen = env["NX_OPT_LISTEN"]
    local = {"0.0.0.0": "127.0.0.1", "::": "::1"}.get(listen, listen)
    port = int(env["NX_OPT_PORT"])
    mode = env["NX_OPT_HTTPS"]
    https_probe = PanelCertProbe if mode == "panel" else LocalHTTPSProbe
    if mode == "off":
        client = http.client.HTTPConnection(local, port, timeout=2)
    else:
        client = https_probe(local, urlsplit(env["NX_OPT_PUBLIC_URL"]).hostname, port)
    managed = env.get("NX_OPT_TELEMT_MODE") == "new"
    web_probe = https_probe("127.0.0.1", env["NX_OPT_WEB_HOST"], 443) if managed else None
    certificate_env = {key: env[key] for key in ("NX_OPT_PUBLIC_URL", "NX_OPT_TELEMT_MODE", "NX_OPT_WEB_HOST")}
    deadline = time.monotonic() + {"acme-http": 100, "panel": 45, "off": 20}[mode]
    certificate_rejected = False
    while time.monotonic() < deadline:
        try:
            if subprocess.run(["systemctl", "is-active", "--quiet", UNIT]).returncode == 0:
                healthy, _ = probe(client, "/health")
                if healthy == 200:
                    status, body = probe(client, "/.well-known/nx-addon.json")
                    if status == 200 and len(body) <= 65536:
                        manifest = json.loads(body)
                        if isinstance(manifest, dict) and manifest.get("slug") == SLUG and manifest.get("version") == version:
                            if mode == "off":
                                return
                            if mode == "panel":
                                check = subprocess.run(
                                    [str(CURRENT / BINARY), "check-certificate", str(STATE_PATH / "tls-panel/cert.pem")],
                                    env=certificate_env,
                                    stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                                )
                                if check.returncode != 0:
                                    certificate_rejected = True
                                    time.sleep(0.5)
                                    continue
                            if web_probe is None:
                                return
                            status, body = probe(web_probe, "/")
                            if status == 200 and DECOY_MARKER.encode() in body:
                                return
        except (OSError, ValueError, http.client.HTTPException):
            pass
        time.sleep(0.5)
    if certificate_rejected:
        raise InstallError("the cached NX certificate is not valid for the configured public hostname(s)")
    raise InstallError("service health check failed; check Telemt Control API, the certificate mode and the addon journal")


def switch_current(target):
    link = INSTALL_DIR / ".next"
    link.unlink(missing_ok=True)
    if target is None:
        CURRENT.unlink(missing_ok=True)
        return
    link.symlink_to(target.name)
    link.replace(CURRENT)


def write_unit(content, target=UNIT_PATH):
    with tempfile.NamedTemporaryFile(dir=target.parent, delete=False) as handle:
        path = Path(handle.name)
        handle.write(content)
    path.chmod(0o644)
    path.replace(target)


def remove_units(targets):
    removed = False
    for unit, path in targets:
        if path.is_file():
            checked_run("systemctl", "disable", "--now", unit)
            path.unlink()
            removed = True
    if removed:
        checked_run("systemctl", "daemon-reload")


def root_owned_entry(path, valid_type):
    info = path.lstat()
    if not valid_type(info.st_mode) or info.st_uid != os.geteuid() or info.st_mode & 0o022:
        raise InstallError("cannot purge an untrusted addon path")


def installed_release_mode(release):
    root_owned_entry(release, stat.S_ISDIR)
    config = release / "config.json"
    root_owned_entry(config, stat.S_ISREG)
    root_owned_entry(release / BINARY, stat.S_ISREG)
    mode = private_json(config).get("telemt_mode", "existing")
    if mode not in ("existing", "new"):
        raise InstallError("cannot verify the installed Telemt mode")
    if mode == "new":
        root_owned_entry(release / PROXY_BINARY, stat.S_ISREG)
        root_owned_entry(release / PROXY_SEED, stat.S_ISREG)
    return mode


def purge_state_paths(path, trees, links):
    parent = path.parent
    if parent.resolve() != parent:
        raise InstallError("cannot purge addon state through an unexpected parent symlink")
    private = parent / "private"
    alternate = private / path.name
    if os.path.lexists(private):
        root_owned_entry(private, stat.S_ISDIR)
    if path.is_symlink():
        target = path.readlink()
        if path.lstat().st_uid != os.geteuid() or target not in (alternate, Path("private") / path.name):
            raise InstallError("cannot purge addon state through an unexpected symlink")
        links.append(path)
    elif os.path.lexists(path):
        if not stat.S_ISDIR(path.lstat().st_mode):
            raise InstallError("addon state is not a directory")
        if os.path.lexists(alternate):
            raise InstallError("addon state exists at both direct and private paths")
        trees.append(path)
    if os.path.lexists(alternate):
        if not stat.S_ISDIR(alternate.lstat().st_mode):
            raise InstallError("private addon state is not a directory")
        trees.append(alternate)


def purge_mounts():
    # mountinfo also identifies bind mounts on the same filesystem.
    mounts = set()
    for row in Path("/proc/self/mountinfo").read_bytes().splitlines():
        escaped = row.split(b" ", 5)[4]
        decoded = re.sub(rb"\\([0-7]{3})", lambda m: bytes([int(m[1], 8)]), escaped)
        mounts.add(Path(os.fsdecode(decoded)))
    return mounts


def require_stopped(unit):
    result = subprocess.run(["systemctl", "show", "--property=ActiveState", "--value", unit],
                            stdout=subprocess.PIPE, text=True)
    if result.returncode != 0 or result.stdout.strip() not in ("inactive", "failed"):
        raise InstallError(f"cannot confirm that {unit} is stopped")


def purge_addon():
    releases = [path for path in INSTALL_DIR.iterdir() if re.fullmatch(r"release-[a-z0-9_]+", path.name)]
    if not os.path.lexists(CURRENT):
        evidence = (UNIT_PATH, PROXY_UNIT_PATH, STATE_PATH, PROXY_STATE, INSTALL_DIR / PROXY_DECOY,
                    STATE_PATH.parent / "private" / STATE_PATH.name, PROXY_STATE.parent / "private" / PROXY_STATE.name)
        if any(os.path.lexists(path) for path in evidence):
            raise InstallError("cannot purge without a verified installation")
        print("No verified Telemt WEB installation to purge.")
        return
    if not CURRENT.is_symlink() or CURRENT.lstat().st_uid != os.geteuid():
        raise InstallError("cannot verify the current addon release")
    target = CURRENT.readlink()
    if not re.fullmatch(r"release-[a-z0-9_]+", str(target)):
        raise InstallError("current addon release points outside the installation directory")
    current = INSTALL_DIR / target
    try:
        mode = installed_release_mode(current)
    except OSError:
        raise InstallError("cannot verify the current addon release files") from None

    targets = [(UNIT, UNIT_PATH, str(CURRENT / BINARY), STATE_PATH)]
    if mode == "new":
        targets.append((PROXY_UNIT, PROXY_UNIT_PATH, f"{CURRENT}/{PROXY_BINARY} {PROXY_CONFIG}", PROXY_STATE))
    trees, links = [], []
    for unit, path, command, state in targets:
        if os.path.lexists(path):
            root_owned_entry(path, stat.S_ISREG)
            lines = path.read_text().splitlines()
            if f"ExecStart={command}" not in lines or f"StateDirectory={state.name}" not in lines:
                raise InstallError(f"cannot verify ownership of {unit}")
        else:
            require_stopped(unit)
        purge_state_paths(state, trees, links)
    if mode == "new":
        site = INSTALL_DIR / PROXY_DECOY
        if os.path.lexists(site):
            root_owned_entry(site, stat.S_ISDIR)
            trees.append(site)
    for release in releases:
        if release != current:
            try:
                if installed_release_mode(release) == mode:
                    trees.append(release)
            except (InstallError, OSError):
                # Leave unexplained files in place.
                pass
    trees.append(current)
    mounts = purge_mounts()
    if not shutil.rmtree.avoids_symlink_attacks:
        raise InstallError("safe recursive deletion is unavailable")
    if any(tree == mount or tree in mount.parents for tree in trees for mount in mounts):
        raise InstallError("cannot purge addon data on a mount point")

    remove_units([(unit, path) for unit, path, _, _ in targets])
    for unit, _, _, _ in targets:
        require_stopped(unit)
    for link in links:
        link.unlink()
    for tree in trees:
        shutil.rmtree(tree)
    CURRENT.unlink()
    print("Purged Telemt WEB installation files and addon-owned data.")
    if mode == "new":
        print("Purged the Telemt proxy managed by this addon.")


def uninstall(purge=False):
    if purge:
        purge_addon()
        return
    own_managed = CURRENT.is_symlink() and private_json(CURRENT / "config.json").get("telemt_mode") == "new"
    targets = [(UNIT, UNIT_PATH)]
    if own_managed:
        targets.append((PROXY_UNIT, PROXY_UNIT_PATH))
    remove_units(targets)
    print(f"Stopped and removed {UNIT}; configuration and history were kept.")
    if own_managed:
        print(f"Stopped managed {PROXY_UNIT}; its data and first profile were kept.")


class UnitSnapshot(NamedTuple):
    unit: str
    path: Path
    data: Optional[bytes]
    active: bool
    state: Path
    had_state: bool


def state_exists(path):
    return os.path.lexists(path) or os.path.lexists(path.parent / "private" / path.name)


def snapshot_unit(unit, path, state):
    data = path.read_bytes() if path.is_file() else None
    active = subprocess.run(["systemctl", "is-active", "--quiet", unit]).returncode == 0
    return UnitSnapshot(unit, path, data, active, state, state_exists(state))


def verify_restored_release(release):
    version = subprocess.check_output([str(release / BINARY), "version"], text=True).strip()
    config = private_json(release / "config.json")
    config.setdefault("https", "off")
    config.setdefault("telemt_mode", "existing")
    config["listen"], config["port"] = binding(config)
    ready(runtime_options(config), version)


def restore_unit_file(saved):
    if saved.data is None:
        saved.path.unlink(missing_ok=True)
    else:
        write_unit(saved.data, saved.path)


def restore_install(old, units):
    print("Restoring the previous service configuration.", file=sys.stderr)

    def attempt(description, action, *args):
        try:
            action(*args)
        except (OSError, InstallError, subprocess.SubprocessError, ValueError):
            print(f"Rollback step failed: {description}.", file=sys.stderr)
            return False
        return True

    # A failure stopping or cleaning the attempted release must not prevent
    # restoring the old link, unit files or running services.
    complete = True
    for saved in units:
        if not saved.path.is_file():
            continue
        complete &= attempt(f"stop {saved.unit}", checked_run, "systemctl", "stop", saved.unit)
        if saved.data is None:
            complete &= attempt(f"disable {saved.unit}", checked_run, "systemctl", "disable", saved.unit)
        if not saved.had_state and state_exists(saved.state):
            if attempt(f"verify {saved.unit} is stopped", require_stopped, saved.unit):
                complete &= attempt(f"clean new state for {saved.unit}",
                                    checked_run, "systemctl", "clean", "--what=state", saved.unit)
            else:
                complete = False

    restored = True
    if old is not None or complete:
        restored = attempt("restore the previous release link", switch_current, old)
    else:
        # Keep the installation record so the operator can retry a purge
        # if the first install could not clean its newly created state.
        print("Kept the failed installation record for cleanup.", file=sys.stderr)
    for saved in units:
        restored &= attempt(f"restore the {saved.unit} file", restore_unit_file, saved)
    restored &= attempt("reload systemd", checked_run, "systemctl", "daemon-reload")
    if restored:
        # Start the managed proxy before the addon that needs it. Restart
        # also handles a service that never stopped during the rollback.
        for saved in reversed(units):
            if saved.active and saved.data is not None:
                restored &= attempt(f"restart the earlier {saved.unit}",
                                    checked_run, "systemctl", "restart", saved.unit)
        if restored and old is not None and units[0].active:
            restored = attempt("check the earlier release", verify_restored_release, old)
            if restored:
                print("The previous Telemt WEB release is running and healthy.", file=sys.stderr)

    if not restored:
        print("Automatic service restoration did not finish.", file=sys.stderr)
    elif not complete:
        print("Rollback restored the service files, with cleanup warnings above.", file=sys.stderr)


def install(args, base, repo):
    old = CURRENT.resolve(strict=True) if CURRENT.is_symlink() else None
    addon_unit = snapshot_unit(UNIT, UNIT_PATH, STATE_PATH)
    units = [addon_unit]
    managed = False
    created_decoy = False
    stage = Path(tempfile.mkdtemp(prefix="release-", dir=INSTALL_DIR))
    switching = False
    committed = False
    try:
        stage_package(args, base, repo, stage)
        env = prepare_config(args, stage, old, addon_unit.active)
        managed = env["NX_OPT_TELEMT_MODE"] == "new"
        version = subprocess.check_output([str(stage / BINARY), "version"], text=True).strip()
        if not TAG.fullmatch("v" + version) or (args.version and args.version != "v" + version):
            raise InstallError("binary version does not match the release tag")
        if managed:
            proxy = snapshot_unit(PROXY_UNIT, PROXY_UNIT_PATH, PROXY_STATE)
            if old is None and (os.path.lexists(proxy.path) or proxy.had_state):
                raise InstallError("managed Telemt service or state already exists; use a clean host or restore its addon configuration")
            units.append(proxy)
            stage_telemt(stage, old, private_json(stage / "config.json"))
            created_decoy = install_decoy(stage)
        else:
            (stage / TELEMT_LICENSE).unlink()
        (stage / TELEMT_ARCHIVE).unlink()
        stage.chmod(0o755)
        switching = True
        switch_current(stage)
        unit_text = login_unit_text(env)
        if managed:
            unit_text = unit_text.replace(
                "After=network.target", f"After=network.target {PROXY_UNIT}\nRequires={PROXY_UNIT}"
            ).replace(
                "CapabilityBoundingSet=\n", "CapabilityBoundingSet=CAP_NET_BIND_SERVICE\nAmbientCapabilities=CAP_NET_BIND_SERVICE\n"
            )
            write_unit(PROXY_UNIT_TEXT.encode(), PROXY_UNIT_PATH)
        write_unit(unit_text.encode())
        checked_run("systemctl", "daemon-reload")
        if managed:
            checked_run("systemctl", "restart", PROXY_UNIT)
        checked_run("systemctl", "restart", UNIT)
        ready(env, version)
        checked_run("systemctl", "enable", UNIT, *([PROXY_UNIT] if managed else []))
        committed = True
        print(f"Installed Telemt WEB {version} as {UNIT}")
        print(f"Admin: {env['NX_OPT_PUBLIC_URL']}")
        if env["NX_OPT_HTTPS"] == "off":
            listen = env["NX_OPT_LISTEN"]
            host = f"[{listen}]" if ":" in listen else listen
            print(f"Reverse proxy upstream: http://{host}:{env['NX_OPT_PORT']}")
        if managed:
            print(f"Telegram WEB: https://{env['NX_OPT_WEB_HOST']}/ (first profile: nx-first-web)")
    finally:
        if switching and not committed:
            restore_install(old, units)
        if not committed and (not CURRENT.is_symlink() or CURRENT.resolve() != stage):
            shutil.rmtree(stage)
            if created_decoy:
                shutil.rmtree(INSTALL_DIR / PROXY_DECOY)
    if committed:
        # Keep one previous release. State and the operator's config live outside this directory.
        for path in INSTALL_DIR.glob("release-*"):
            if path not in (stage, old) and path.is_dir() and not path.is_symlink():
                shutil.rmtree(path)


def main():
    base, repo = sys.argv[1:]
    with os.fdopen(3, "rb") as options:
        argv = [os.fsdecode(value) for value in options.read().split(b"\0")[:-1]]
    parser = InstallArgumentParser(prog="install.sh", allow_abbrev=False)
    parser.add_argument("--method", choices=["script"], default="script")
    parser.add_argument("--version")
    parser.add_argument("--binary-file")
    parser.add_argument("--sha256")
    parser.add_argument("--config", help="path to a root-only JSON configuration")
    parser.add_argument("--opt", action="append", default=[])
    parser.add_argument("--panel-url")
    parser.add_argument("--claim-code")
    parser.add_argument("--uninstall", action="store_true")
    parser.add_argument("--purge", action="store_true", help="also remove addon-owned data with --uninstall")
    args = parser.parse_args(argv)
    if args.purge and not args.uninstall:
        raise InstallError("--purge requires --uninstall")
    if args.version and not TAG.fullmatch(args.version):
        raise InstallError("--version must be a release tag such as v0.2.0")
    if os.uname().sysname != "Linux" or not Path("/run/systemd/system").is_dir():
        raise InstallError("Linux with a running systemd is required")
    if Path("/etc/systemd/system/nx-telemt-web.service").exists():
        raise InstallError("an older Telemt WEB installation exists; use a clean host")
    os.umask(0o077)
    for directory in (INSTALL_DIR.parent, INSTALL_DIR):
        try:
            directory.mkdir(mode=0o755)
        except FileExistsError:
            if (
                directory.is_symlink() or not directory.is_dir()
                or directory.stat().st_uid != 0 or directory.stat().st_mode & 0o022
            ):
                raise InstallError("installation path must be a regular directory") from None
        else:
            directory.chmod(0o755)
    with (INSTALL_DIR / ".lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        if args.uninstall:
            uninstall(args.purge)
        else:
            install(args, Path(base), repo)


try:
    main()
except InstallError as error:
    sys.exit(f"install: {error}")
except (OSError, ValueError, tarfile.TarError, subprocess.SubprocessError):
    sys.exit("install: could not read the package, configuration or service files")
PY
