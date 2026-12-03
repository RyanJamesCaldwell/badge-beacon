import os
import rp2
from machine import Pin

# STAGE is supplied by the host and is unique to this operation.
namespace = {}
with open(STAGE + "/install.py") as source:
    exec(source.read(), namespace)
TARGET = namespace["TARGET"]
files = (("app.py", "__init__.py"), ("capture.py", "capture.py"), ("icon.png", "icon.png"), ("config.json", "config.json"))
existing = namespace["manifest"](TARGET)
plan = namespace["menu_plan"]()
expected = {name: namespace["file_digest"](STAGE + "/" + staged) for staged, name in files}

# Complete ownership and menu validation before any app write or writable mount.
flash = rp2.Flash()
block_count, block_size = flash.ioctl(4, 0), flash.ioctl(5, 0)
device = rp2.Flash(start=0, len=block_count * block_size - 1024 * 1024)
stat = os.statvfs("/system")
if block_size != stat[0] or not 0 <= device.ioctl(4, 0) - stat[2] <= 16:
    raise RuntimeError("unrecognized system filesystem layout")
if rp2.is_msc_busy():
    raise RuntimeError("USB storage is busy; eject it before installing")
namespace["save_menu_plan"](plan)

unmounted = False
writable = False
pins = (Pin.board.CL0, Pin.board.CL1, Pin.board.CL2, Pin.board.CL3)
try:
    os.umount("/system")
    unmounted = True
    os.mount(os.VfsFat(device), "/system")
    writable = True
    if not namespace["exists"](TARGET):
        os.mkdir(TARGET)
    namespace["app_receipt"](TARGET, expected, existing)
    for staged, name in files:
        namespace["atomic_write"](TARGET + "/" + name, namespace["read"](STAGE + "/" + staged, True))
    if plan["current"] != plan["updated"]:
        namespace["atomic_write"](namespace["MENU"], plan["updated"])
    namespace["app_receipt"](TARGET, expected)
    os.sync()
finally:
    if writable:
        os.sync()
        os.umount("/system")
    if unmounted:
        os.mount(os.VfsFat(device), "/system", readonly=True)
    for pin in pins:
        Pin(pin, Pin.OUT, value=0)
namespace["save_menu_plan"](plan, True)
namespace["clear_removal"]()
print("beacon files installed; original menu saved on badge; /system restored read-only")
