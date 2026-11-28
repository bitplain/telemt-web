# Telemt WEB for NX Panel

<a name="english-overview"></a>

English · [Русский](README.ru.md)

**Telemt WEB** automatically installs a Telegram WEB proxy on a clean Linux server or connects to an existing Telemt installation. Click **Open** in NX to issue a WEB link with a QR code, view active sessions and traffic usage, or revoke access. You can sign in with a username and password or through GitHub.

## Requirements

- Linux amd64 or arm64 with systemd.
- NX Panel 0.2.1 or later.
- A separate HTTPS address for the admin interface.

On systems with APT or DNF, the installer uses the configured system repositories to install missing dependencies. It needs Python 3.9+ to run, curl for downloads, and OpenSSL 3+ when verifying a release signature on the host. Installed tools that meet the requirements are reused. For a manual installation, obtain the installer file before running it. NX can transfer the file to the server over SSH. [Installation methods in NX](https://docs.nx-panel.org/addons/directory#over-ssh)

[Telemt WEB documentation](https://github.com/telemt/telemt/blob/3.5.17/docs/WEB/WEB_PROXY.en.md)

## Install through NX

Once the release has been published and reviewed, open **Services → Addons → Browse → Telemt WEB → Install**. Select **As a service** and choose the target server. Select installation over SSH if needed.

### Sign in to the admin interface

For a new installation, the wizard offers username and password sign-in. Keep the username `admin` or choose your own, then enter a password in the NX wizard. The password must be at least 10 characters and no more than 72 bytes. The installed configuration stores a bcrypt hash of the password.

The admin interface opens in English by default. Use **Русский** on the sign-in screen or in the admin interface to switch languages. Your browser keeps the choice across sign-in and refreshes.

You can enable GitHub sign-in on its own or alongside password sign-in. In your GitHub OAuth App, set **Homepage URL** to the admin address. For **Authorization callback URL**, append `/auth/github/callback` to that address. Enter the Client ID, Client Secret, and numeric ID of the authorized account. A regular update preserves the selected sign-in methods, including GitHub-only sign-in on existing installations. [Configure a GitHub OAuth App](https://docs.github.com/en/apps/oauth-apps/building-oauth-apps/creating-an-oauth-app)

### Install a new Telemt server

Select a clean Linux server. For automatic HTTPS, choose `acme-http` and accept the certificate issuer’s terms. This choice installs a new Telemt. For an NX certificate, choose `panel` and then `new`. Enter the admin domain and a separate WEB proxy domain. Both A records must point to the selected server. The server needs inbound TCP 443 and the selected admin port, TCP 8090 by default. ACME also needs TCP 80. If the WEB domain has multiple A records or the server is behind NAT, enter its exact public IPv4 address in the wizard.

Each signed archive includes an unmodified Telemt 3.5.17 build from the upstream project. The installer starts it as a separate service and creates a WEB vhost, a local Control API, and the first profile, `nx-first-web`. The addon obtains and renews TLS certificates for both domains. After registration, open the addon and click **Link and QR** next to `nx-first-web`. NX's periodic health check tests the writable Control API and the local managed WEB endpoint.

For SSH installation with **The panel brings them**, NX downloads and verifies the release and uploads it to the server. The target server needs no access to GitHub in this mode. It still needs access to Telegram, ACME for automatic certificates, and system repositories for any missing dependencies. If NX already has a certificate covering both domains, you can choose `panel` mode instead of ACME.

[ACME challenges for certificate issuance](https://letsencrypt.org/docs/challenge-types/)

### Connect an existing Telemt server

Choose `off` if your HTTPS reverse proxy serves the admin interface. For an NX certificate, choose `panel` and then `existing`. Enter the existing Telemt Control API address and complete Authorization header. You need a working WEB vhost without a `base_path`, public TCP 443, and a loopback Control API with `read_only = false`. Set `secure = true` in `[general.modes]` to issue DD links. The tested Telemt version is 3.5.17. In this mode NX's health check covers the Control API.

| Wizard field | Example or value |
| --- | --- |
| HTTPS certificate | `acme-http` installs a new Telemt. `off` connects to an existing Telemt behind your HTTPS proxy. `panel` uses an NX certificate and lets you choose either mode |
| Addon port | An available TCP port between 1024 and 65535. Defaults to `8090` |
| Public admin address | `https://telemt-admin.example.com:8090`. In `panel` mode, the port in the URL matches the selected port |
| Telegram WEB domain | `telegram-proxy.example.com` |
| Telemt Control API URL | For `existing` mode, `http://127.0.0.1:9091` or your local address |
| Telemt Authorization header | For `existing` mode, the full header value from the Control API configuration |
| Administrator username and password | For username and password sign-in |
| GitHub Client ID, Client Secret, and account ID | When GitHub sign-in is enabled |
| Traffic history time zone | For example, `UTC`. Choose it before collecting traffic history |

In `acme-http` and `panel` modes, enter the same HTTPS address in **Where the panel will reach it**. The addon host must be able to reach the NX address specified in the wizard. When the service responds, approve registration. The **Open** button opens the admin interface with the selected sign-in method. In `panel` mode, the addon obtains its certificate at first startup using the installation claim code and refreshes it using a token with the `certificates:read` scope.

If the public port is already in use, the installer reports it before replacing the service. Choose a different port in the wizard and in the public address. If GitHub sign-in is enabled, update the callback URL as well. The Telegram WEB proxy still uses TCP 443.

If a reverse proxy serves the admin interface in `existing` mode, choose `off`. Set the service’s local port and point the reverse proxy to it. Enter the proxy’s HTTPS address in **Public admin address**. You can use the same address for the addon in NX if the panel can reach it. The addon needs the paths `/.well-known/nx-addon.json`, `/health`, `/nx/setup`, and `/nx/events` to be reachable through the proxy.

[Install from NX](https://docs.nx-panel.org/start/install-addon) · [NX addon certificates](https://docs.nx-panel.org/addons/directory#https-for-the-addon)

## Install manually from this bundle

Use `off` with an existing HTTPS reverse proxy. Copy the template and fill in your settings. Set your own `admin_password` in the initial installation file. The installer saves its hash and reuses it when updating. The original file containing the password is only needed to supply the initial settings.

```sh
sha256sum -c SHA256SUMS
sudo install -d -m 0700 /etc/nx-addon-telemt-web
sudo install -m 0600 config.example.json /etc/nx-addon-telemt-web/config.json
sudoedit /etc/nx-addon-telemt-web/config.json
sudo sh ./install.sh --method script
```

On the first manual installation, if `port` is omitted, the installer uses `8090` if available or selects a free local port. It prints the address after installation and saves it for updates. Point your existing HTTPS reverse proxy to the displayed address. The following example uses upstream port 8090 inside an existing Nginx HTTPS server block.

```nginx
location / {
    access_log off;
    proxy_pass http://127.0.0.1:8090;
    proxy_set_header Host $http_host;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_set_header X-Forwarded-For $remote_addr;
    proxy_set_header X-Forwarded-Proto https;
}
```

Register a custom addon under **Services → Addons** and enter its HTTPS address, health path `/health`, and entry path `/`. The addon manages Telemt through its local API, so it does not need permission to manage NX users or nodes.

To apply changes to a manual configuration, pass `--config /etc/nx-addon-telemt-web/config.json` to the installer. For a separate binary archive, pass `--binary-file FILE --sha256 HASH` with a trusted checksum. An installation from the bundle reuses saved settings. Updates through the NX wizard preserve history and registration. The installer checks service health and restores the previous release if the check fails.

The installer, when downloaded separately, fetches the latest release from GitHub. When NX does not supply a checksum, the installer verifies `SHA256SUMS.sig` against Bitplain’s public key before using the archive’s SHA-256 checksum, including when the package files are local. Use the installer and archive from the same release. If you kept an earlier installer, download the current one before updating. To pin this release, add `--version v0.5.4`.

History and registration files are in `/var/lib/nx-addon-telemt-web`. The command `sudo sh ./install.sh --uninstall` stops and removes the service while preserving settings and history. Use `sudo journalctl -u nx-addon-telemt-web.service` for diagnostics.

To remove addon data as well, pass `--uninstall --purge` or select **Delete its data too** in NX. This permanently removes the addon’s stored settings, traffic history, and local registration data. In `new` mode it also removes the Telemt instance created by this addon and its profiles. Any existing Telemt instance and your original manual configuration file under `/etc` are preserved. Remove the addon’s registration separately in NX. [Removing addons in NX](https://docs.nx-panel.org/addons/directory#removing-an-addon)

## Verification checklist

1. On a disposable systemd VM, point the admin and WEB domains at the server and open the ports listed above. Install in `new` mode with `acme-http` and password sign-in. Provide the installation values described above and approve registration in NX.
2. Open the addon from NX and sign in. Check that `/health` returns HTTP 200, open the link and QR code for `nx-first-web`, and connect using a Telegram client with WEB proxy support.
3. Run the installer again with the same settings. Check that the first link, selected sign-in method, and traffic history are preserved. On a separate `existing` test installation, switch the Control API to read-only and check that `/health` returns HTTP 503. Restore write access and check HTTP 200 again.
4. On the disposable VM, uninstall and check that the data remains. Then repeat with `--uninstall --purge` and verify that the addon’s data is removed and files belonging to other services are preserved.

The v0.5.2 checks ran on Ubuntu 24.04 ARM64 and Ubuntu 24.04 amd64 under QEMU. They used the signed installer and a test ACME CA. The ARM64 test covered the upgrade from v0.5.1. The clean amd64 test covered HTTPS, password sign-in, the first QR code, and a real Telegram response through the proxy. Both runs checked read-only detection, data retention on uninstall, and preservation of an independent Telemt service on purge.

For v0.5.3, an Ubuntu 24.04 ARM64 VM with GitHub access blocked verified a fresh install from the uploaded archive and an upgrade from v0.5.2. QR codes matched the WEB links, Telegram returned a live protocol response, and the upgrade preserved the links and traffic history. A regular uninstall kept the saved data. Purge removed the managed Telemt instance and kept the original manual configuration. In stock NX 0.2.1, the manual registration and **Open** button were tested. Automatic SSH actions require a trusted catalogue listing.

For v0.5.4, clean Ubuntu 24.04 ARM64 VMs verified installation from the uploaded archive using the `acme-http` wizard answers, test ACME certificates, QR codes, and live Telegram responses. With only the local WEB listener blocked, the addon's health endpoint returned HTTP 503 while the Control API remained writable. Health returned HTTP 200 after recovery. A deliberate service startup failure during an upgrade rolled back to a working v0.5.3. The subsequent successful upgrade kept the original links, settings and traffic history.

## Build and publish

You need the Go version specified in `go.mod`, Python 3, tar, and curl. The build script downloads the pinned upstream archives and license, checks their SHA-256 digests, and includes them in the corresponding release archives.

```sh
go test ./...
go vet ./...
go run github.com/nx-panel/addon-kit/cmd/nx-addon check nx-addon.json
./build-release.sh
```

Sign the manifest before building, then sign `SHA256SUMS` with the same key. The installer in the release archive must match `install.sh` at the Git tag. The build script copies it without changes. Submit the repository link, contact information, and public key through the NX form. Keep the private signing key and user configurations outside the repository.

[NX release requirements](https://docs.nx-panel.org/addons/manifest#signing) · [Submit to the catalogue](https://addons.nexora-panel.org/submit?lang=en)

## License

Telemt WEB is an independent addon by Bitplain. Its source code is distributed under the [MIT License](LICENSE). The bundled Telemt binary is unmodified and remains under the [Telemt Public License](https://github.com/telemt/telemt/blob/3.5.17/LICENSE), included as `TELEMT-LICENSE.txt` in each archive. Dependency licenses and upstream source and build information are listed in [THIRD_PARTY_NOTICES.txt](THIRD_PARTY_NOTICES.txt).
