"""Run the official AirPane v1.5.1 or v1.5.2 bootstrap in a fresh profile, never the desktop.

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
RELEASES = {
    "db83dd561ad40428f1e8e7434cb71c9601583313ff6bb782cbc78a21cba2cd1d": ("1.5.1", "1.0.0-rc.6", 64, b""),
    "a50fb47c040e2305552686da251dd885879903800b142d7371bfc8c2c023c437":
        ("1.5.2", "1.0.0", 74, b"AirPane-QuietShift-Bridge-v1"),
}
NODE = "86fc4785327db5f5c7558dc6156c543b433c313e813a222e088086222ab4afa6"


def sha(data):
    return hashlib.sha256(data).hexdigest()


def unpack(raw, root, expected, marker):
    # The v1.5.1 archive has no comment. Require the v1.5.2 marker when present.
    # Only inspect previously authenticated release binaries.
    archives = []
    at = 0
    while True:
        at = raw.find(b"PK\x05\x06", at)
        if at < 0:
            break
        count, length, offset, comment = struct.unpack_from("<HIIH", raw, at + 10)
        start = at - length - offset
        end = at + 22 + comment
        if (start > 0 and count == expected and raw[at + 22:end] == marker
                and raw[start:start + 4] == b"PK\x03\x04"):
            archives.append(raw[start:end])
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
    digest = sha(raw)
    if digest not in RELEASES:
        raise ValueError("Expected an official AirPane 1.5.1 or 1.5.2 Windows release")
    app, baseline, count, marker = RELEASES[digest]
    unpack(raw, root, count, marker)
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
    assert before["bundled"] == baseline and not before["current"]
    assert result["policy"] == "compatible" and result["active"] == after["current"]
    version = after["current"].split(".")
    assert len(version) == 3 and version[0] == "1" and all(p.isdecimal() for p in version)
    assert not after["trial"] and not after["pending"] and not after["blocked"]
    assert sha(exe.read_bytes()) == digest
    return {"version": app, "files": count, "sha256": digest, "source": trust["source"],
            "plan": plan, "before": before, "check": result, "after": after, "application": off}


if __name__ == "__main__":
    if not __debug__ or os.name != "nt" or len(sys.argv) > 2:
        sys.exit("Use Python 3.10+ on Windows without -O. Optional argument: path to the v1.5.1 or v1.5.2 EXE")
    exe = Path(sys.argv[1]) if len(sys.argv) == 2 else ROOT / "dist/AirPane-v1.5.1.exe"
    with tempfile.TemporaryDirectory(prefix="AirPane-legacy-check-") as temp:
        print(json.dumps(check(exe, Path(temp).resolve()), indent=2))
