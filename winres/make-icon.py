"""Rebuild the artwork only when a source image changes.

Run `python winres/make-icon.py` with Pillow 12.3 and Node sharp 0.34.5, then
`go run github.com/tc-hib/go-winres@v0.3.3 make --arch amd64 --out cmd/airpane/rsrc`.
Normal Go builds use the checked-in resources and need neither image tool.
"""

from io import BytesIO
from pathlib import Path
import struct
import subprocess

from PIL import Image, ImageEnhance, ImageFilter

RES = Path(__file__).resolve().parent
UI = RES.parent / "internal" / "ui"
SIZES = (16, 20, 24, 28, 32, 36, 40, 44, 48, 56, 60, 64, 72, 80, 96, 128, 256)


def artwork(image, size):
    frame = image.resize((size, size), Image.Resampling.LANCZOS)
    if size >= 80:
        return frame
    rgb = frame.convert("RGB")
    if size <= 32:
        sharpen = ImageFilter.UnsharpMask(0.65, 56 if size <= 20 else 32, 4)
    else:
        rgb = ImageEnhance.Color(rgb).enhance(1.1)
        rgb = ImageEnhance.Contrast(rgb).enhance(1.04)
        sharpen = ImageFilter.UnsharpMask(1, 57, 3)
    rgb = rgb.filter(sharpen)
    rgb.putalpha(frame.getchannel("A"))
    return rgb


def make_icon():
    # The tray has its own drawing with brighter eyes and fewer reflections.
    render = "require('sharp')(process.argv[1], {density:216}).resize(1024).png().toBuffer().then(b => process.stdout.write(b))"
    png = subprocess.check_output(["node", "-e", render, str(UI / "airpane.svg")], cwd=RES)
    small = Image.open(BytesIO(png)).convert("RGBA")
    large = Image.open(RES / "icon.png").convert("RGBA")

    # ICONDIR and one ICONDIRENTRY for each 32-bit PNG. A zero dimension means 256.
    header = bytearray(struct.pack("<HHH", 0, 1, len(SIZES)))
    payload = bytearray()
    for size in SIZES:
        frame = artwork(small if size <= 32 else large, size)
        buf = BytesIO()
        frame.save(buf, format="PNG", compress_level=9)
        data = buf.getvalue()
        dim = size % 256
        offset = 6 + 16 * len(SIZES) + len(payload)
        header += struct.pack("<BBBBHHII", dim, dim, 0, 0, 1, 32, len(data), offset)
        payload += data
        if size == 128:
            (UI / "airpane.png").write_bytes(data)
    (RES / "icon.ico").write_bytes(header + payload)


if __name__ == "__main__":
    make_icon()
