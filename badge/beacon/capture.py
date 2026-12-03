import sys

import machine
import uctypes
from machine import Pin
from badgeware import screen

sys.path.insert(0, "/system/apps")
import beacon

FRAME_PATH = "/state/beacon-frame.rgba"


def capture(state):
    try:
        beacon.show_sample(state)
        image = machine.mem32[id(screen) + 4]
        if not 0x20000000 <= image < 0x20080000:
            raise RuntimeError("unexpected native Image layout")
        pixels = machine.mem32[image]
        stride = machine.mem32[image + 8]
        bytes_per_pixel = machine.mem32[image + 12]
        if (screen.width, screen.height, stride, bytes_per_pixel) != (160, 120, 640, 4):
            raise RuntimeError("unsupported framebuffer geometry")
        if not 0x20000000 <= pixels <= 0x20080000 - stride * screen.height:
            raise RuntimeError("unexpected framebuffer address")
        with open(FRAME_PATH, "wb") as frame:
            frame.write(uctypes.bytearray_at(pixels, stride * screen.height))
        print("captured real framebuffer:", state, screen.width, screen.height)
    finally:
        for pin in beacon.PINS:
            Pin(pin, Pin.OUT, value=0)
