"""Project-owned menu transforms and on-device installation receipts.

The original firmware menu stays on the badge. No stock source is bundled.
"""
import os
import json
import hashlib
import binascii

MENU = "/system/apps/menu/__init__.py"
TARGET = "/system/apps/beacon"
MARKER = ".badge-beacon.json"
MENU_BACKUP = "/state/beacon-menu-original.py"
MENU_RECEIPT = "/state/beacon-menu.json"
REMOVAL_RECEIPT = "/state/beacon-app-removal.json"
FILES = ("__init__.py", "capture.py", "icon.png", "config.json")
ENTRY = '    ("agent beacon", "beacon"),\n'
PAGINATION = (
    ("            x = len(icons) % 3\n            y = math.floor(len(icons) / 3)\n",
     "            slot = len(icons) % 6\n            x = slot % 3\n            y = math.floor(slot / 3)\n"),
    ("            icons.append(Icon(pos, name, len(icons), sprite))",
     "            icons.append(Icon(pos, name, slot, sprite))"),
    ("        icons[i].draw()\n",
     "        if i // 6 == active // 6:\n            icons[i].draw()\n"),
)


def exists(path):
    try:
        os.stat(path)
        return True
    except OSError:
        return False


def read(path, binary=False):
    with open(path, "rb" if binary else "r") as source:
        return source.read()


def digest(data):
    if isinstance(data, str):
        data = data.encode()
    return binascii.hexlify(hashlib.sha256(data).digest()).decode()


def file_digest(path):
    value = hashlib.sha256()
    with open(path, "rb") as source:
        while True:
            chunk = source.read(1024)
            if not chunk:
                break
            value.update(chunk)
    return binascii.hexlify(value.digest()).decode()


def replace_once(source, before, after):
    if source.count(before) != 1:
        raise RuntimeError("menu has an unexpected layout; refusing to overwrite it")
    return source.replace(before, after, 1)


def add_entry(original):
    updated = replace_once(original, '    ("badge", "badge"),\n',
                           '    ("badge", "badge"),\n' + ENTRY)
    for before, after in PAGINATION:
        updated = replace_once(updated, before, after)
    return updated


def atomic_write(path, data):
    temporary, previous = path + ".beacon-new", path + ".beacon-previous"
    if exists(temporary) or exists(previous):
        raise RuntimeError("an earlier write needs recovery: " + path)
    with open(temporary, "wb") as target:
        target.write(data.encode() if isinstance(data, str) else data)
        target.flush()
    had_previous = exists(path)
    if had_previous:
        os.rename(path, previous)
    try:
        os.rename(temporary, path)
    except OSError:
        if had_previous:
            os.rename(previous, path)
        raise
    if had_previous:
        os.remove(previous)


def removal_pending():
    for suffix in (".beacon-new", ".beacon-previous"):
        if exists(REMOVAL_RECEIPT + suffix):
            raise RuntimeError("app removal recovery file exists; inspect it before continuing")
    if not exists(REMOVAL_RECEIPT):
        return False
    receipt = json.loads(read(REMOVAL_RECEIPT))
    if receipt != {"product": "badge-beacon", "schema": 1, "target": TARGET}:
        raise RuntimeError("invalid app removal receipt; refusing to change the badge")
    return True


def clear_removal():
    if removal_pending():
        os.sync()  # Persist the completed app change before clearing its guard.
        os.remove(REMOVAL_RECEIPT)
        os.sync()


def manifest(path):
    """Return current owned hashes, or refuse every unrecognized collision."""
    pending = removal_pending()
    if not exists(path):
        return None
    names = os.listdir(path)
    if not names and pending and path == TARGET:
        return {}
    if any(name not in FILES + (MARKER,) for name in names):
        raise RuntimeError("unrecognized files in badge app; refusing to change " + path)
    actual = {name: file_digest(path + "/" + name) for name in names if name != MARKER}
    if MARKER in names:
        receipt = json.loads(read(path + "/" + MARKER))
        if not isinstance(receipt, dict) or receipt.get("product") != "badge-beacon" or receipt.get("schema") != 1:
            raise RuntimeError("invalid app ownership receipt: " + path)
        expected, previous = receipt.get("files"), receipt.get("previous", {})
        if not isinstance(expected, dict) or set(expected) != set(FILES) or not isinstance(previous, dict):
            raise RuntimeError("invalid app ownership hashes: " + path)
        for name, value in actual.items():
            if value not in (expected.get(name), previous.get(name)):
                raise RuntimeError("owned app was edited; refusing to overwrite " + path + "/" + name)
        return actual
    raise RuntimeError("existing app has no Badge Beacon ownership receipt: " + path)


def app_receipt(path, expected, previous=None):
    value = {"product": "badge-beacon", "schema": 1, "files": expected}
    if previous:
        value["previous"] = previous
    atomic_write(path + "/" + MARKER, json.dumps(value))


def menu_plan():
    current = read(MENU)
    if exists(MENU_RECEIPT):
        receipt = json.loads(read(MENU_RECEIPT))
        original = read(MENU_BACKUP)
        if not isinstance(receipt, dict) or receipt.get("schema") != 1 or digest(original) != receipt.get("original"):
            raise RuntimeError("invalid menu backup receipt; inspect the saved menu")
        if digest(current) not in (receipt.get("original"), receipt.get("installed"), receipt.get("previous")):
            raise RuntimeError("menu changed since installation; refusing to overwrite it")
    else:
        if ENTRY in current:
            raise RuntimeError("existing menu entry has no Badge Beacon ownership receipt")
        original = current
        if exists(MENU_BACKUP) and read(MENU_BACKUP) != original:
            raise RuntimeError("unrecognized original menu backup; refusing to replace it")
    updated = add_entry(original)
    for path in (MENU, MENU_BACKUP, MENU_RECEIPT):
        if exists(path + ".beacon-new") or exists(path + ".beacon-previous"):
            raise RuntimeError("menu recovery file exists; inspect it before continuing")
    return {"current": current, "original": original, "updated": updated}


def save_menu_plan(plan, final=False):
    if not exists(MENU_BACKUP):
        atomic_write(MENU_BACKUP, plan["original"])
    receipt = {"schema": 1, "original": digest(plan["original"]), "installed": digest(plan["updated"])}
    if not final:
        receipt["previous"] = digest(plan["current"])
    atomic_write(MENU_RECEIPT, json.dumps(receipt))


def remove_app(path, hashes):
    if hashes is None:
        clear_removal()
        return
    # The external receipt outlives the app receipt, covering interruption between
    # its deletion and rmdir. It only authorizes retrying an empty target directory.
    if not removal_pending():
        atomic_write(REMOVAL_RECEIPT, json.dumps({"product": "badge-beacon", "schema": 1, "target": path}))
        os.sync()
    expected = {name: hashes.get(name, "") for name in FILES}
    app_receipt(path, expected)
    for name in FILES:
        if exists(path + "/" + name):
            os.remove(path + "/" + name)
    os.remove(path + "/" + MARKER)
    os.rmdir(path)
    clear_removal()
