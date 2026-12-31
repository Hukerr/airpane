"""Run the official AirPane v1.5.1 bootstrap in a fresh profile, never the desktop.

Opt-in Windows test. Downloads a compatible SDK from the official QuietShift
feed. No application feed requests, signing keys or installed profile needed.
"""
import hashlib
import io
import json
import os
import struct
import subprocess
import sys
import tempfile
import zipfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
RELEASE = "db83dd561ad40428f1e8e7434cb71c9601583313ff6bb782cbc78a21cba2cd1d"
NODE = "86fc4785327db5f5c7558dc6156c543b433c313e813a222e088086222ab4afa6"


def sha(data):
    return hashlib.sha256(data).hexdigest()


def unpack(raw, root):
    # The old go-embedded ZIP had no archive comment. Accept only the
    # unique, expected 64-entry archive in this exact published binary.
    archives = []
    at = 0
    while True:
        at = raw.find(b"PK\x05\x06", at)
        if at < 0:
            break
        count, length, offset, comment = struct.unpack_from("<HIIH", raw, at + 10)
        start = at - length - offset
        if start > 0 and count == 64 and not comment and raw[start:start + 4] == b"PK\x03\x04":
            archives.append(raw[start:at + 22])
        at += 4
    assert len(archives) == 1
    with zipfile.ZipFile(io.BytesIO(archives[0])) as archive:
        for row in archive.infolist():
            target = root / row.filename
            assert target.resolve().is_relative_to(root)
            data = archive.read(row)
            assert sha(data) == row.comment.decode("ascii")
            target.parent.mkdir(parents=True, exist_ok=True)
            with target.open("xb") as dest:
                dest.write(data)


def check(exe, root):
    raw = exe.read_bytes()
    if sha(raw) != RELEASE:
        raise ValueError("Use the published AirPane-v1.5.1.exe, SHA-256 " + RELEASE)
    unpack(raw, root)
    node = root / "runtime/node.exe"
    assert sha(node.read_bytes()) == NODE
    home = root / "profile"
    home.mkdir()
    env = {k: os.environ[k] for k in ("SystemRoot", "SystemDrive")}
    for name in ("USERPROFILE", "HOME", "TEMP", "TMP", "LOCALAPPDATA", "APPDATA"):
        env[name] = str(home)

    def call(*args):
        return json.loads(subprocess.check_output(
            [node, "start.cjs", *args], cwd=root, env=env,
            timeout=35, creationflags=subprocess.CREATE_NO_WINDOW,
        ))

    trust = json.loads((root / "bootstrap/trust.json").read_bytes())
    assert trust == json.loads((ROOT / "tools/quietshift-auto/bootstrap/trust.json").read_bytes())
    old = json.loads((root / "quietshift.auto.json").read_bytes())
    current = json.loads((ROOT / "quietshift.auto.json").read_bytes())
    for key in ("publicKey", "id", "url", "target", "sdk"):
        assert old[key] == current[key], key
    plan = call("native", "--sdk-plan")
    assert plan == {"format": "quietshift/sdk-plan/1", "enabled": True, "intervalMs": 3600000}
    call("checks", "off")
    before = call("sdk")
    result = call("sdk", "check")
    after = call("sdk")
    off = call("checks", "plan", "0", "startup")
    assert not off["enabled"] and off["choice"] == "off"
    assert before["bundled"] == "1.0.0-rc.6" and not before["current"]
    assert result["policy"] == "compatible" and result["active"] == after["current"]
    version = after["current"].split(".")
    assert len(version) == 3 and version[0] == "1" and all(p.isdecimal() for p in version)
    assert not after["trial"] and not after["pending"] and not after["blocked"]
    assert sha(exe.read_bytes()) == RELEASE
    return {"version": "1.5.1", "files": 64, "sha256": RELEASE, "source": trust["source"],
            "plan": plan, "before": before, "check": result, "after": after, "application": off}


if __name__ == "__main__":
    if not __debug__ or os.name != "nt" or len(sys.argv) > 2:
        sys.exit("Use Python 3.10+ on Windows without -O. Optional argument: path to AirPane-v1.5.1.exe")
    exe = Path(sys.argv[1]) if len(sys.argv) == 2 else ROOT / "dist/AirPane-v1.5.1.exe"
    with tempfile.TemporaryDirectory(prefix="AirPane-151-check-") as temp:
        print(json.dumps(check(exe, Path(temp).resolve()), indent=2))
