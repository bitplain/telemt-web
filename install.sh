#!/bin/sh
set -eu

# The tagged installer and the signed release asset must be identical.
repository='bitplain/telemt-web'
package_dir=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)

if [ "$(id -u)" != 0 ]; then
    printf '%s\n' 'install: run as root' >&2
    exit 1
fi
command -v python3 >/dev/null 2>&1 || {
    printf '%s\n' 'install: Python 3 is required' >&2
    exit 1
}

# NX can supply secrets as options. Keep them off the long-running Python argv.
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

exec python3 - "$package_dir" "$repository" <<'PY'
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
from urllib.parse import urlsplit

SLUG = "telemt-web"
UNIT = "nx-addon-telemt-web.service"
UNIT_PATH = Path("/etc/systemd/system") / UNIT
INSTALL_DIR = Path("/opt/nx-addons") / SLUG
CURRENT = INSTALL_DIR / "current"
CONFIG_PATH = Path("/etc/nx-addon-telemt-web/config.json")
STATE_PATH = Path("/var/lib/nx-addon-telemt-web")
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
}
GITHUB_OPTIONS = {
    "github_client_id": "clientId",
    "github_client_secret": "clientSecret",
    "github_user_id": "allowedUserId",
}
UNIT_TEXT = f"""[Unit]
Description=Telemt WEB addon for NX Panel
After=network.target

[Service]
Type=simple
DynamicUser=yes
StateDirectory={STATE_PATH.name}
StateDirectoryMode=0700
EnvironmentFile={CURRENT}/runtime.env
LoadCredential=github_oauth:{CURRENT}/credentials/github_oauth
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
    if not isinstance(config, dict) or set(config) - set(OPTION_NAMES) - {"github_oauth", "telemt_auth"}:
        raise InstallError("configuration contains unknown fields")
    return config


def archive_digest(path):
    digest = hashlib.sha256()
    with path.open("rb") as handle:
        for block in iter(lambda: handle.read(1024 * 1024), b""):
            digest.update(block)
    return digest.hexdigest()


def read_checksums(path, name):
    for line in path.read_text().splitlines():
        fields = line.split()
        if len(fields) == 2 and fields[1].removeprefix("*") == name:
            return fields[0]
    raise InstallError("SHA256SUMS is missing the package checksum")


def download(url, target, limit):
    checked_run("curl", "--fail", "--silent", "--show-error", "--location", "--proto", "=https",
                "--max-time", "180", "--max-filesize", str(limit), "--output", str(target), url)


def verified_remote_checksum(release, name, stage):
    if shutil.which("openssl") is None:
        raise InstallError("OpenSSL 3 or newer is required to verify a GitHub release")
    sums = stage / "SHA256SUMS"
    encoded_signature = stage / "SHA256SUMS.sig"
    download(f"{release}/SHA256SUMS", sums, 65536)
    download(f"{release}/SHA256SUMS.sig", encoded_signature, 1024)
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
    payload.write_bytes(b"nx-addon SHA256SUMS v1\n" + sums.read_bytes())
    sig = stage / "release-signature"
    sig.write_bytes(signature)
    verified = subprocess.run(
        ["openssl", "pkeyutl", "-verify", "-rawin", "-pubin", "-keyform", "DER",
         "-inkey", str(key), "-in", str(payload), "-sigfile", str(sig)],
        stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
    )
    if verified.returncode != 0:
        raise InstallError("release checksum signature did not match the developer key")
    return read_checksums(sums, name)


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
        expected = expected or read_checksums(base / "SHA256SUMS", name)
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
        expected = expected or verified_remote_checksum(release, name, stage)
        download(f"{release}/{name}", source, 52428800)
    if not DIGEST.fullmatch(expected) or not hmac.compare_digest(archive_digest(source), expected.lower()):
        raise InstallError("binary package checksum did not match")
    with tarfile.open(source, "r:gz") as archive:
        member = archive.next()
        if (
            member is None or member.name != BINARY or not member.isfile()
            or not 0 < member.size <= 50 * 1024 * 1024
        ):
            raise InstallError("expected a package containing a single Telemt WEB binary")
        with archive.extractfile(member) as data, (stage / BINARY).open("wb") as executable:
            shutil.copyfileobj(data, executable)
        if archive.next() is not None:
            raise InstallError("unexpected file in binary package")
    source.unlink()
    (stage / BINARY).chmod(0o755)


def read_options(config, options):
    github = config.get("github_oauth", {})
    if not isinstance(github, dict):
        raise InstallError("github_oauth must be an object")
    github = dict(github)
    for option in options:
        key, sep, value = option.partition("=")
        if not sep or key not in {*OPTION_NAMES, *GITHUB_OPTIONS, "telemt_auth"}:
            raise InstallError("unknown or invalid installation option")
        if key == "github_user_id":
            if not re.fullmatch(r"[1-9][0-9]{0,18}", value) or int(value) > 9223372036854775807:
                raise InstallError("GitHub user ID must be a positive integer")
            github[GITHUB_OPTIONS[key]] = int(value)
        elif key in GITHUB_OPTIONS:
            github[GITHUB_OPTIONS[key]] = value
        else:
            config[key] = value
    config["github_oauth"] = github


def binding(config):
    https = config.get("https", "off")
    if https not in ("panel", "off"):
        raise InstallError("https must be panel or off")
    default_listen = "0.0.0.0" if https == "panel" else "127.0.0.1"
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
    read_options(config, args.opt)
    config.setdefault("https", "off")
    config.setdefault("telemt_api_url", DEFAULT_TELEMT_API)
    if old_config is not None:
        config.setdefault("port", old_config.get("port", DEFAULT_PORT))
    automatic = old is None and not args.claim_code and config["https"] == "off" and "port" not in config
    address, port = binding(config)
    active_binding = binding(old_config) if old_config is not None and was_active else None
    config["listen"] = address
    config["port"] = select_port(address, port, automatic, active_binding)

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
    (cred_dir / "github_oauth").write_text(json.dumps(config.get("github_oauth")), encoding="utf-8")
    token = config.get("telemt_auth")
    if not isinstance(token, str) or not token or any(ord(char) < 32 for char in token):
        raise InstallError("telemt_auth must be the complete Authorization header")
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


class PanelCertProbe(http.client.HTTPSConnection):
    def __init__(self, address, public_host, port):
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
        context.check_hostname = False
        # Local readiness requests have no credentials. Pin the leaf before HTTP.
        context.verify_mode = ssl.CERT_NONE
        super().__init__(public_host, port, context=context, timeout=2)
        self.probe_address = address
        self.probe_context = context

    def connect(self):
        with (STATE_PATH / "tls-panel/cert.pem").open(encoding="ascii") as handle:
            match = PEM_LEAF.search(handle.read(1 << 20))
        if match is None:
            raise OSError("panel certificate cache has no leaf")
        leaf = ssl.PEM_cert_to_DER_cert(match.group(0))
        stream = socket.create_connection((self.probe_address, self.port), self.timeout)
        try:
            self.sock = self.probe_context.wrap_socket(stream, server_hostname=self.host)
            if not hmac.compare_digest(leaf, self.sock.getpeercert(binary_form=True) or b""):
                raise ssl.SSLError("local TLS certificate did not match the panel cache")
        except BaseException:
            stream.close()
            self.close()
            raise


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
    https = env["NX_OPT_HTTPS"] == "panel"
    if https:
        client = PanelCertProbe(local, urlsplit(env["NX_OPT_PUBLIC_URL"]).hostname, port)
    else:
        client = http.client.HTTPConnection(local, port, timeout=2)
    deadline = time.monotonic() + (45 if https else 20)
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
                            if not https:
                                return
                            check = subprocess.run(
                                [str(CURRENT / BINARY), "check-certificate", str(STATE_PATH / "tls-panel/cert.pem")],
                                env={"NX_OPT_PUBLIC_URL": env["NX_OPT_PUBLIC_URL"]},
                                stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                            )
                            if check.returncode == 0:
                                return
                            certificate_rejected = True
        except (OSError, ValueError, http.client.HTTPException):
            pass
        time.sleep(0.5)
    if certificate_rejected:
        raise InstallError("the cached NX certificate is not valid for the public admin hostname")
    raise InstallError("service health check failed; check Telemt Control API, the certificate mode and the addon journal")


def switch_current(target):
    link = INSTALL_DIR / ".next"
    link.unlink(missing_ok=True)
    if target is None:
        CURRENT.unlink(missing_ok=True)
        return
    link.symlink_to(target.name)
    link.replace(CURRENT)


def write_unit(content):
    with tempfile.NamedTemporaryFile(dir=UNIT_PATH.parent, delete=False) as handle:
        path = Path(handle.name)
        handle.write(content)
    path.chmod(0o644)
    path.replace(UNIT_PATH)


def uninstall():
    if UNIT_PATH.is_file():
        checked_run("systemctl", "disable", "--now", UNIT)
        UNIT_PATH.unlink()
        checked_run("systemctl", "daemon-reload")
    print(f"Stopped and removed {UNIT}; configuration and history were kept.")


def install(args, base, repo):
    old = CURRENT.resolve(strict=True) if CURRENT.is_symlink() else None
    backup_unit = UNIT_PATH.read_bytes() if UNIT_PATH.is_file() else None
    was_active = subprocess.run(["systemctl", "is-active", "--quiet", UNIT]).returncode == 0
    stage = Path(tempfile.mkdtemp(prefix="release-", dir=INSTALL_DIR))
    switching = False
    committed = False
    try:
        stage_package(args, base, repo, stage)
        env = prepare_config(args, stage, old, was_active)
        version = subprocess.check_output([str(stage / BINARY), "version"], text=True).strip()
        if not TAG.fullmatch("v" + version) or (args.version and args.version != "v" + version):
            raise InstallError("binary version does not match the release tag")
        stage.chmod(0o755)
        switching = True
        switch_current(stage)
        write_unit(UNIT_TEXT.encode())
        checked_run("systemctl", "daemon-reload")
        checked_run("systemctl", "restart", UNIT)
        ready(env, version)
        checked_run("systemctl", "enable", UNIT)
        committed = True
        print(f"Installed Telemt WEB {version} as {UNIT}")
        print(f"Admin: {env['NX_OPT_PUBLIC_URL']}")
        if env["NX_OPT_HTTPS"] == "off":
            listen = env["NX_OPT_LISTEN"]
            host = f"[{listen}]" if ":" in listen else listen
            print(f"Reverse proxy upstream: http://{host}:{env['NX_OPT_PORT']}")
    finally:
        if switching and not committed:
            print("Restoring the previous service configuration.", file=sys.stderr)
            try:
                checked_run("systemctl", "stop", UNIT)
                switch_current(old)
                if backup_unit is None:
                    UNIT_PATH.unlink(missing_ok=True)
                else:
                    write_unit(backup_unit)
                checked_run("systemctl", "daemon-reload")
                if was_active:
                    checked_run("systemctl", "start", UNIT)
            except (OSError, InstallError):
                print("Automatic service restoration did not finish.", file=sys.stderr)
        if not committed and (not CURRENT.is_symlink() or CURRENT.resolve() != stage):
            shutil.rmtree(stage)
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
    args = parser.parse_args(argv)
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
            uninstall()
        else:
            install(args, Path(base), repo)


try:
    main()
except InstallError as error:
    sys.exit(f"install: {error}")
except (OSError, ValueError, tarfile.TarError, subprocess.SubprocessError):
    sys.exit("install: could not read the package, configuration or service files")
PY
