import ast
import contextlib
import io
import json
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch


ROOT = Path(__file__).resolve().parents[1]


def load_installer():
    source = (ROOT / "install.sh").read_text(encoding="utf-8")
    python = source.split("<<'PY'\n", 1)[1].rsplit("\nPY", 1)[0]
    tree = ast.parse(python)
    # Load the installer functions without invoking the root-only CLI.
    tree.body.pop()
    namespace = {}
    exec(compile(tree, "install.sh", "exec"), namespace)
    return namespace


def wizard_answers(https, **answers):
    manifest = json.loads((ROOT / "nx-addon.json").read_text(encoding="utf-8"))
    answers["https"] = https
    visible = {}
    for option in manifest["install"]["options"]:
        if all(visible.get(key) == value for key, value in option.get("when", {}).items()):
            key = option["key"]
            value = answers.get(key, option.get("default"))
            if value is not None:
                visible[key] = str(value).lower() if isinstance(value, bool) else str(value)
    return visible


class WizardTest(unittest.TestCase):
    def setUp(self):
        self.installer = load_installer()

    def prepare(self, options):
        with tempfile.TemporaryDirectory() as scratch:
            stage = Path(scratch)
            with patch.dict(self.installer, {
                "CONFIG_PATH": stage / "no-config.json",
                "bind_probe": lambda address, port: port,
                "hash_admin_password": lambda *args: "test-hash",
                "checked_run": lambda *args, **kwargs: None,
            }):
                args = SimpleNamespace(
                    config=None, opt=[f"{key}={value}" for key, value in options.items()],
                    panel_url="https://panel.example.com", claim_code="test-claim",
                )
                env = self.installer["prepare_config"](args, stage, None)
                return env, json.loads((stage / "config.json").read_text(encoding="utf-8"))

    def test_acme_installs_new_without_a_mode_answer(self):
        options = wizard_answers(
            "acme-http", acme_terms=True, public_url="https://admin.example.com:8090",
            web_host="web.example.com", telemt_public_ip="192.0.2.42", admin_password="test-password",
        )
        self.assertNotIn("telemt_mode", options)
        self.assertNotIn("telemt_auth", options)
        env, config = self.prepare(options)
        self.assertEqual(env["NX_OPT_TELEMT_MODE"], "new")
        self.assertEqual(config["telemt_public_ip"], "192.0.2.42")

    def test_off_connects_existing_with_the_default_loopback_api(self):
        options = wizard_answers(
            "off", public_url="https://admin.example.com", web_host="web.example.com",
            telemt_auth="Bearer test-token", admin_password="test-password",
        )
        self.assertNotIn("acme_terms", options)
        self.assertNotIn("telemt_mode", options)
        env, config = self.prepare(options)
        self.assertEqual(env["NX_OPT_TELEMT_MODE"], "existing")
        self.assertEqual(env["NX_OPT_TELEMT_API_URL"], "http://127.0.0.1:9091")
        self.assertEqual(config["telemt_auth"], "Bearer test-token")

    def test_panel_existing_uses_control_api_answers(self):
        options = wizard_answers(
            "panel", telemt_mode="existing", public_url="https://admin.example.com:8090",
            web_host="web.example.com", panel_telemt_api_url="http://127.0.0.1:9191",
            panel_telemt_auth="Bearer test-token", admin_password="test-password",
        )
        env, config = self.prepare(options)
        self.assertEqual(env["NX_OPT_HTTPS"], "panel")
        self.assertEqual(env["NX_OPT_TELEMT_API_URL"], "http://127.0.0.1:9191")
        self.assertEqual(config["telemt_auth"], "Bearer test-token")
        self.assertFalse(set(config) & set(self.installer["PANEL_WIZARD_OPTIONS"]))

    def test_panel_new_uses_ipv4_and_ignores_existing_credentials(self):
        options = wizard_answers(
            "panel", public_url="https://admin.example.com:8090", web_host="web.example.com",
            panel_telemt_public_ip="192.0.2.42", panel_telemt_auth="unused",
            panel_telemt_api_url="http://127.0.0.1:9191", admin_password="test-password",
        )
        env, config = self.prepare(options)
        self.assertEqual(env["NX_OPT_TELEMT_MODE"], "new")
        self.assertEqual(env["NX_OPT_TELEMT_API_URL"], "http://127.0.0.1:9091")
        self.assertEqual(config["telemt_public_ip"], "192.0.2.42")
        self.assertNotEqual(config["telemt_auth"], "unused")


class RollbackTest(unittest.TestCase):
    def setUp(self):
        self.installer = load_installer()
        self.scratch = tempfile.TemporaryDirectory()
        self.addCleanup(self.scratch.cleanup)
        self.root = Path(self.scratch.name)
        self.current = self.root / "current"
        self.current.symlink_to("attempted")

    def unit(self, name, old=None, active=False, had_state=False):
        unit_path = self.root / name
        unit_path.write_bytes(b"new unit")
        state = self.root / f"{name}.state"
        state.mkdir()
        return self.installer["UnitSnapshot"](name, unit_path, old, active, state, had_state)

    def rollback(self, old, units, fail=None):
        calls = []

        def systemctl(*args):
            calls.append(args)
            if args == fail:
                raise self.installer["InstallError"]("simulated failure")

        def verify(release):
            calls.append(("verify", release))

        with patch.dict(self.installer, {
            "INSTALL_DIR": self.root, "CURRENT": self.current,
            "checked_run": systemctl, "verify_restored_release": verify,
            "require_stopped": lambda unit: None,
        }), contextlib.redirect_stderr(io.StringIO()):
            self.installer["restore_install"](old, units)
        return calls

    def test_failed_stop_still_restores_active_release_and_verifies_it(self):
        old = self.root / "previous"
        addon = self.unit("addon", b"old addon", True, True)
        proxy = self.unit("proxy", b"old proxy", True, True)
        calls = self.rollback(old, [addon, proxy], ("systemctl", "stop", "addon"))
        self.assertEqual(self.current.readlink(), Path("previous"))
        self.assertEqual(addon.path.read_bytes(), b"old addon")
        self.assertEqual(proxy.path.read_bytes(), b"old proxy")
        self.assertNotIn(("systemctl", "clean", "--what=state", "addon"), calls)
        self.assertEqual(calls[-3:], [
            ("systemctl", "restart", "proxy"), ("systemctl", "restart", "addon"), ("verify", old),
        ])

    def test_failed_first_install_cleans_only_new_state(self):
        addon = self.unit("addon", had_state=True)
        proxy = self.unit("proxy")
        calls = self.rollback(None, [addon, proxy])
        self.assertFalse(self.current.is_symlink())
        self.assertFalse(addon.path.exists())
        self.assertFalse(proxy.path.exists())
        self.assertIn(("systemctl", "clean", "--what=state", "proxy"), calls)
        self.assertNotIn(("systemctl", "clean", "--what=state", "addon"), calls)

    def test_failed_cleanup_keeps_record_for_purge(self):
        addon = self.unit("addon")
        self.rollback(None, [addon], ("systemctl", "clean", "--what=state", "addon"))
        self.assertEqual(self.current.readlink(), Path("attempted"))
        self.assertFalse(addon.path.exists())
