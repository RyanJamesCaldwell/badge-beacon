#!/usr/bin/env python3
import struct
import zlib
from pathlib import Path

SIZE = 24
pixels = bytearray(SIZE * SIZE * 4)


def dot(x, y, color, radius=0):
    for dy in range(-radius, radius + 1):
        for dx in range(-radius, radius + 1):
            px, py = x + dx, y + dy
            if 0 <= px < SIZE and 0 <= py < SIZE:
                pos = (py * SIZE + px) * 4
                pixels[pos:pos + 4] = bytes(color)


def line(a, b, color):
    x0, y0 = a
    x1, y1 = b
    steps = max(abs(x1 - x0), abs(y1 - y0))
    for i in range(steps + 1):
        dot(round(x0 + (x1 - x0) * i / steps), round(y0 + (y1 - y0) * i / steps), color, 1)


for y in range(SIZE):
    for x in range(SIZE):
        distance = (x - 11.5) ** 2 + (y - 11.5) ** 2
        if distance <= 10.5 ** 2:
            dot(x, y, (5, 12, 23, 255))
        if 9 ** 2 <= distance <= 10.5 ** 2:
            dot(x, y, (38, 231, 234, 255))

points = [(3, 12), (7, 12), (9, 8), (12, 17), (15, 7), (17, 12), (21, 12)]
for start, end in zip(points, points[1:]):
    line(start, end, (211, 250, 55, 255))


def chunk(kind, data):
    return struct.pack(">I", len(data)) + kind + data + struct.pack(">I", zlib.crc32(kind + data) & 0xFFFFFFFF)


rows = b"".join(b"\0" + pixels[y * SIZE * 4:(y + 1) * SIZE * 4] for y in range(SIZE))
png = (
    b"\x89PNG\r\n\x1a\n"
    + chunk(b"IHDR", struct.pack(">IIBBBBB", SIZE, SIZE, 8, 6, 0, 0, 0))
    + chunk(b"IDAT", zlib.compress(rows, 9))
    + chunk(b"IEND", b"")
)
destination = Path(__file__).resolve().parent.parent / "badge" / "beacon" / "icon.png"
destination.write_bytes(png)
print("generated", destination)
