"""Device install tests use project-authored menu snippets, not firmware source."""
import json
import os
import pathlib
import tempfile
import types
import unittest
from unittest import mock

ROOT = pathlib.Path(__file__).resolve().parents[1]
ORIGINAL = '''# synthetic menu fixture owned by this project
apps = [
    ("badge", "badge"),
]
            x = len(icons) % 3
            y = math.floor(len(icons) / 3)
            icons.append(Icon(pos, name, len(icons), sprite))
        icons[i].draw()
'''


class FakeOS:
    def __init__(self):
        self.mounts = []

    def __getattr__(self, name):
        return getattr(os, name)

    def statvfs(self, path):
        return (512, 512, 2048)

    def umount(self, path):
        self.mounts.append(("unmount", path))

    def mount(self, device, path, **kwargs):
        self.mounts.append(("mount", path, kwargs.get("readonly", False)))

    def VfsFat(self, device):
        return device

    def sync(self):
        pass


class Flash:
    def __init__(self, start=0, len=None):
        self.blocks = 4096 if len is None else len // 512

    def ioctl(self, operation, _):
        return self.blocks if operation == 4 else 512


class Pin:
    OUT = 1
    board = types.SimpleNamespace(CL0=0, CL1=1, CL2=2, CL3=3)

    def __init__(self, *args, **kwargs):
        pass


class MenuInstallTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = pathlib.Path(self.temp.name)
        self.menu = self.root / "system/apps/menu/__init__.py"
        self.menu.parent.mkdir(parents=True)
        self.menu.write_text(ORIGINAL)
        self.stage = self.root / "state/unique-stage"
        self.stage.mkdir(parents=True)
        for name in ("app.py", "capture.py", "icon.png", "config.json"):
            (self.stage / name).write_bytes(("new project fixture: " + name).encode())
        script = self.rewrite((ROOT / "badge/menu/install.py").read_text())
        (self.stage / "install.py").write_text(script)
        self.ns = {}
        exec(compile(script, "install.py", "exec"), self.ns)
        self.fake_os = FakeOS()

    def rewrite(self, script):
        return script.replace('"/system', '"' + str(self.root / "system")).replace('"/state', '"' + str(self.root / "state"))

    def run_operation(self, name):
        script = self.rewrite((ROOT / "badge/menu" / name).read_text())
        with mock.patch.dict("sys.modules", {
            "os": self.fake_os,
            "rp2": types.SimpleNamespace(Flash=Flash, is_msc_busy=lambda: False),
            "machine": types.SimpleNamespace(Pin=Pin),
        }):
            exec(compile(script, name, "exec"), {"STAGE": str(self.stage)})

    def files(self):
        return {str(p.relative_to(self.root)): p.read_bytes() for p in self.root.rglob("*") if p.is_file()}

    def test_fresh_install_is_repeatable_and_restores_exact_on_device_menu(self):
        self.run_operation("deploy.py")
        installed = self.menu.read_text()
        self.assertEqual(installed.count('("agent beacon", "beacon")'), 1)
        backup = self.root / "state/beacon-menu-original.py"
        self.assertEqual(backup.read_text(), ORIGINAL)
        marker = self.root / "system/apps/beacon/.badge-beacon.json"
        self.assertEqual(json.loads(marker.read_text())["product"], "badge-beacon")
        self.run_operation("deploy.py")
        self.assertEqual(self.menu.read_text(), installed)
        self.run_operation("restore.py")
        self.assertEqual(self.menu.read_text(), ORIGINAL)
        self.assertFalse(marker.parent.exists())
        self.assertFalse(backup.exists())
        self.assertTrue(self.fake_os.mounts[-1][-1])

    def test_unreceipted_app_is_untouched_before_any_mount(self):
        app = self.root / "system/apps/beacon"
        app.mkdir()
        (app / "__init__.py").write_text("# someone else's app\n")
        before = self.files()
        for operation in ("deploy.py", "restore.py"):
            with self.assertRaisesRegex(RuntimeError, "ownership receipt"):
                self.run_operation(operation)
            self.assertEqual(self.files(), before)
            self.assertEqual(self.fake_os.mounts, [])

    def test_existing_menu_entry_without_receipt_is_not_adopted(self):
        self.menu.write_text(self.ns["add_entry"](ORIGINAL))
        before = self.files()
        for operation in ("deploy.py", "restore.py"):
            with self.assertRaisesRegex(RuntimeError, "ownership receipt"):
                self.run_operation(operation)
            self.assertEqual(self.files(), before)
            self.assertEqual(self.fake_os.mounts, [])

    def test_unrelated_badge_app_is_not_inspected_or_removed(self):
        app = self.root / "system/apps/my-app"
        app.mkdir()
        content = b"# unrelated app\n"
        (app / "__init__.py").write_bytes(content)
        self.run_operation("deploy.py")
        self.run_operation("restore.py")
        self.assertEqual((app / "__init__.py").read_bytes(), content)

    def test_interrupted_uninstall_can_retry_with_partial_owned_app(self):
        self.run_operation("deploy.py")
        remove = os.remove
        interrupted = False

        def remove_once(path):
            nonlocal interrupted
            if path.endswith("/beacon/capture.py") and not interrupted:
                interrupted = True
                raise OSError("synthetic interrupted removal")
            remove(path)

        with mock.patch.object(self.fake_os, "remove", side_effect=remove_once, create=True):
            with self.assertRaises(OSError):
                self.run_operation("restore.py")
        app = self.root / "system/apps/beacon"
        self.assertTrue((app / ".badge-beacon.json").exists())
        self.assertFalse((app / "__init__.py").exists())
        self.run_operation("restore.py")
        self.assertFalse(app.exists())
        self.assertEqual(self.menu.read_text(), ORIGINAL)

    def interrupted_final_removal(self):
        self.run_operation("deploy.py")
        target = self.root / "system/apps/beacon"
        rmdir = os.rmdir

        def fail_target(path):
            if path == str(target):
                raise OSError("synthetic interrupted rmdir")
            rmdir(path)

        with mock.patch.object(self.fake_os, "rmdir", side_effect=fail_target, create=True):
            with self.assertRaises(OSError):
                self.run_operation("restore.py")
        self.assertTrue(target.exists())
        self.assertEqual(list(target.iterdir()), [])
        self.assertTrue((self.root / "state/beacon-app-removal.json").exists())
        self.assertEqual(self.menu.read_text(), ORIGINAL)
        return target

    def test_final_directory_removal_can_retry_after_receipt_is_deleted(self):
        target = self.interrupted_final_removal()
        self.run_operation("restore.py")
        self.assertFalse(target.exists())
        self.assertFalse((self.root / "state/beacon-app-removal.json").exists())
        self.assertEqual(self.menu.read_text(), ORIGINAL)

    def test_reinstall_after_interrupted_removal_clears_pending_receipt(self):
        target = self.interrupted_final_removal()
        self.run_operation("deploy.py")
        self.assertTrue((target / ".badge-beacon.json").exists())
        self.assertFalse((self.root / "state/beacon-app-removal.json").exists())
        self.run_operation("restore.py")
        self.assertFalse(target.exists())
        self.assertEqual(self.menu.read_text(), ORIGINAL)

    def test_empty_foreign_directory_is_not_adopted_without_removal_receipt(self):
        target = self.root / "system/apps/beacon"
        target.mkdir()
        before = self.files()
        for operation in ("deploy.py", "restore.py"):
            with self.assertRaisesRegex(RuntimeError, "ownership receipt"):
                self.run_operation(operation)
            self.assertEqual(self.files(), before)
            self.assertTrue(target.exists())
            self.assertEqual(self.fake_os.mounts, [])

    def test_removal_receipt_cannot_authorize_unknown_nonempty_app(self):
        target = self.interrupted_final_removal()
        (target / "__init__.py").write_text("# foreign content added after removal\n")
        before = self.files()
        self.fake_os.mounts.clear()
        for operation in ("deploy.py", "restore.py"):
            with self.assertRaisesRegex(RuntimeError, "ownership receipt"):
                self.run_operation(operation)
            self.assertEqual(self.files(), before)
            self.assertEqual(self.fake_os.mounts, [])

    def test_removal_receipt_for_another_target_is_rejected(self):
        marker = self.root / "state/beacon-app-removal.json"
        marker.write_text(json.dumps({"product": "badge-beacon", "schema": 1, "target": "/system/apps/other"}))
        before = self.files()
        for operation in ("deploy.py", "restore.py"):
            with self.assertRaisesRegex(RuntimeError, "invalid app removal receipt"):
                self.run_operation(operation)
            self.assertEqual(self.files(), before)
            self.assertEqual(self.fake_os.mounts, [])

    def test_owned_app_edits_and_extra_files_are_preserved(self):
        self.run_operation("deploy.py")
        self.fake_os.mounts.clear()
        app = self.root / "system/apps/beacon/__init__.py"
        app.write_text("# user edit\n")
        before = self.files()
        with self.assertRaises(RuntimeError):
            self.run_operation("deploy.py")
        self.assertEqual(self.files(), before)
        self.assertEqual(self.fake_os.mounts, [])

        app.write_bytes((self.stage / "app.py").read_bytes())
        extra = app.parent / "my-notes.txt"
        extra.write_text("keep this user file")
        before = self.files()
        for operation in ("deploy.py", "restore.py"):
            with self.assertRaises(RuntimeError):
                self.run_operation(operation)
            self.assertEqual(self.files(), before)
            self.assertEqual(self.fake_os.mounts, [])

    def test_menu_refusal_does_not_prevent_a_later_uninstall_retry(self):
        self.run_operation("deploy.py")
        installed = self.menu.read_text()
        self.menu.write_text(installed + "# user edit\n")
        before = self.files()
        self.fake_os.mounts.clear()
        with self.assertRaises(RuntimeError):
            self.run_operation("restore.py")
        self.assertEqual(self.files(), before)
        self.assertEqual(self.fake_os.mounts, [])
        self.menu.write_text(installed)
        self.run_operation("restore.py")
        self.assertEqual(self.menu.read_text(), ORIGINAL)

    def test_unknown_menu_layout_and_recovery_files_survive(self):
        self.menu.write_text("# different firmware\n")
        before = self.files()
        with self.assertRaises(RuntimeError):
            self.run_operation("deploy.py")
        self.assertEqual(self.files(), before)
        self.assertEqual(self.fake_os.mounts, [])
        self.menu.write_text(ORIGINAL)
        recovery = pathlib.Path(str(self.menu) + ".beacon-previous")
        recovery.write_text("recovery")
        before = self.files()
        with self.assertRaises(RuntimeError):
            self.run_operation("deploy.py")
        self.assertEqual(self.files(), before)
        self.assertEqual(self.fake_os.mounts, [])


if __name__ == "__main__":
    unittest.main()
