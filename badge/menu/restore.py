import os
import rp2
from machine import Pin

namespace = {}
with open(STAGE + "/install.py") as source:
    exec(source.read(), namespace)
target = namespace["TARGET"]
existing = namespace["manifest"](target)
plan = namespace["menu_plan"]()

# A failed preflight changes no app or menu and leaves no restore staging guard.
flash = rp2.Flash()
block_count, block_size = flash.ioctl(4, 0), flash.ioctl(5, 0)
device = rp2.Flash(start=0, len=block_count * block_size - 1024 * 1024)
stat = os.statvfs("/system")
if block_size != stat[0] or not 0 <= device.ioctl(4, 0) - stat[2] <= 16:
    raise RuntimeError("unrecognized system filesystem layout")
if rp2.is_msc_busy():
    raise RuntimeError("USB storage is busy; eject it before restoring")
namespace["save_menu_plan"](plan)

unmounted = False
writable = False
pins = (Pin.board.CL0, Pin.board.CL1, Pin.board.CL2, Pin.board.CL3)
try:
    os.umount("/system")
    unmounted = True
    os.mount(os.VfsFat(device), "/system")
    writable = True
    if plan["current"] != plan["original"]:
        namespace["atomic_write"](namespace["MENU"], plan["original"])
    namespace["remove_app"](target, existing)
    os.sync()
finally:
    if writable:
        os.sync()
        os.umount("/system")
    if unmounted:
        os.mount(os.VfsFat(device), "/system", readonly=True)
    for pin in pins:
        Pin(pin, Pin.OUT, value=0)
for path in (namespace["MENU_RECEIPT"], namespace["MENU_BACKUP"]):
    if namespace["exists"](path):
        os.remove(path)
print("original on-device menu restored; beacon removed; /system restored read-only")
