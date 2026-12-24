#!/usr/bin/env python3
"""Pack Synology DSM 7 packages (.spk) from Linux binaries built by build.sh.

Usage: scripts/package-synology.py BINARY ARCH OUTPUT.spk    ARCH: amd64 | arm64 | armv7
The result is unsigned: install it in Package Center > Manual Install.
"""
import hashlib
import io
import pathlib
import subprocess
import sys
import tarfile

ROOT = pathlib.Path(__file__).resolve().parent.parent
SOURCE = ROOT / "deploy" / "synology"
# DSM platform families of each Go architecture.
ARCHES = {
    "amd64": "x86_64",
    "arm64": "armv8",
    "armv7": "armv7 alpine alpine4k armada370 armada375 armada38x armadaxp comcerto2k monaco",
}


def add(archive, name, data, mode=0o644):
    info = tarfile.TarInfo(name)
    info.size, info.mode = len(data), mode
    archive.addfile(info, io.BytesIO(data))


def main():
    if len(sys.argv) != 4 or sys.argv[2] not in ARCHES:
        sys.exit(__doc__)
    binary, arch, output = pathlib.Path(sys.argv[1]).read_bytes(), sys.argv[2], pathlib.Path(sys.argv[3])
    machine = {"amd64": 62, "arm64": 183, "armv7": 40}[arch]
    if binary[:4] != b"\x7fELF" or int.from_bytes(binary[18:20], "little") != machine:
        sys.exit(f"{sys.argv[1]} is not a Linux {arch} binary")
    version = (ROOT / "VERSION").read_text().strip()

    payload = io.BytesIO()
    with tarfile.open(fileobj=payload, mode="w:gz", format=tarfile.USTAR_FORMAT) as archive:
        add(archive, "bin/openplayx-connector", binary, 0o755)
        add(archive, "share/COPYING", (ROOT / "COPYING").read_bytes())
    package = payload.getvalue()

    build = subprocess.run(["git", "-C", str(ROOT), "rev-list", "--count", "HEAD"],
                           capture_output=True, text=True, check=True).stdout.strip()
    fields = {
        "package": "openplayx-connector", "version": f"{version}-{int(build):04d}",
        "os_min_ver": "7.0-40000", "arch": ARCHES[arch],
        "displayname": "OpenPlayX Connector", "maintainer": "OpenPlayX",
        "maintainer_url": "https://openplayx.com", "support_url": "https://github.com/openplayx/openplayx-connector/issues",
        "description": "Reach the home media services you choose from the OpenPlayX app.",
        "description_chs": "在 OpenPlayX App 中访问你选择共享的家庭媒体服务。",
        "adminprotocol": "http", "adminport": "9080", "adminurl": "/",
        "thirdparty": "yes", "startable": "yes", "ctl_stop": "yes",
        "checksum": hashlib.md5(package).hexdigest(),
    }
    output.parent.mkdir(parents=True, exist_ok=True)
    with tarfile.open(output, "w", format=tarfile.USTAR_FORMAT) as spk:
        add(spk, "INFO", "".join(f'{k}="{v}"\n' for k, v in fields.items()).encode())
        add(spk, "package.tgz", package)
        for script in sorted((SOURCE / "scripts").iterdir()):
            add(spk, f"scripts/{script.name}", script.read_bytes(), 0o755)
        add(spk, "conf/privilege", (SOURCE / "conf" / "privilege").read_bytes())
        for page in sorted((SOURCE / "wizard").iterdir()):
            add(spk, f"WIZARD_UIFILES/{page.name}", page.read_bytes())
        for icon in ("PACKAGE_ICON.PNG", "PACKAGE_ICON_256.PNG"):
            add(spk, icon, (SOURCE / icon).read_bytes())
    print(output)


main()
