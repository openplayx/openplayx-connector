#!/usr/bin/env python3
"""Pin the native packages the Connector may install (src/native_packages.json).

Change a version below and run this script: it records the address, size and
SHA-256 of every package. GitHub publishes digests; other files are downloaded
once to compute theirs. The Connector installs nothing that is not listed here.
Usage: scripts/update-native-packages.py [cache directory]
"""
import hashlib
import json
import os
import pathlib
import subprocess
import sys
import tempfile
import urllib.request

ROOT = pathlib.Path(__file__).resolve().parent.parent
JELLYFIN, FFMPEG = "12.4", "8.1.3-2"
QBITTORRENT, QBITTORRENT_TAG = "5.1.4", "release-5.1.4_v2.0.12"
PROWLARR = "3.2.1.5871"
YTDLP, DENO, QUICKJS = "2026.12.12", "2.9.10", "0.19.0"

cache = pathlib.Path(sys.argv[1] if len(sys.argv) > 1 else tempfile.mkdtemp())
releases = {}


def github(repository, tag, asset, name, kind, binary):
    if (repository, tag) not in releases:
        raw = subprocess.check_output(["gh", "api", f"repos/{repository}/releases/tags/{tag}"])
        releases[repository, tag] = {a["name"]: a for a in json.loads(raw)["assets"]}
    entry = releases[repository, tag][asset]
    algorithm, digest = entry["digest"].split(":")
    assert algorithm == "sha256" and len(digest) == 64
    return {"name": name, "url": entry["browser_download_url"], "size": entry["size"], "sha256": digest, "format": kind, "binary": binary}


def hashed(url, name, kind, binary):
    path = cache / url.rsplit("/", 1)[1]
    if not path.exists():
        request = urllib.request.Request(url, headers={"User-Agent": "package-pinning"})
        with urllib.request.urlopen(request) as response, open(f"{path}.part", "wb") as out:
            while block := response.read(1 << 20):
                out.write(block)
        os.rename(f"{path}.part", path)
    digest = hashlib.sha256()
    with open(path, "rb") as file:
        while block := file.read(1 << 20):
            digest.update(block)
    return {"name": name, "url": url, "size": path.stat().st_size, "sha256": digest.hexdigest(), "format": kind, "binary": binary}


def ffmpeg(suffix, kind="tar.xz"):
    return github("jellyfin/jellyfin-ffmpeg", f"v{FFMPEG}", f"jellyfin-ffmpeg_{FFMPEG}_portable_{suffix}-gpl.{kind}", "ffmpeg", kind, "ffmpeg.exe" if kind == "zip" else "ffmpeg")


def jellyfin(system, arch, file, kind):
    return hashed(f"https://repo.jellyfin.org/files/server/{system}/stable/v{JELLYFIN}/{arch}/{file}.{kind}", "jellyfin", kind, "jellyfin/jellyfin.exe" if system == "windows" else "jellyfin/jellyfin")


def qbittorrent(arch):
    return [github("userdocs/qbittorrent-nox-static", QBITTORRENT_TAG, f"{arch}-qbittorrent-nox", "qbittorrent-nox", "file", "qbittorrent-nox")]


def prowlarr(build, kind="tar.gz"):
    return [github("Prowlarr/Prowlarr", f"v{PROWLARR}", f"Prowlarr.master.{PROWLARR}.{build}.{kind}", "prowlarr", kind, "Prowlarr/Prowlarr.Console.exe" if kind == "zip" else "Prowlarr/Prowlarr")]


def ytdlp(asset, runtime, *build):
    binary = "yt-dlp.exe" if "_win" in asset else asset
    return [github("yt-dlp/yt-dlp", YTDLP, f"{asset}.zip", "yt-dlp", "zip", binary), runtime] + ([ffmpeg(*build)] if build else [])


def deno(target):
    return github("denoland/deno", f"v{DENO}", f"deno-{target}.zip", "deno", "zip", "deno.exe" if "windows" in target else "deno")


def quickjs(asset):
    return github("quickjs-ng/quickjs", f"v{QUICKJS}", asset, "qjs", "file", "qjs")


qb = {"amd64": "x86_64", "arm64": "aarch64", "arm": "armhf", "386": "x86", "riscv64": "riscv64"}
# The portable ffmpeg needs glibc: musl systems use the one they have
# installed. Jellyfin for Windows brings its own.
manifest = {
    "jellyfin": {"version": JELLYFIN, "platforms": {
        "linux/amd64": [jellyfin("linux", "amd64", f"jellyfin_{JELLYFIN}-amd64", "tar.gz"), ffmpeg("linux64")],
        "linux/arm64": [jellyfin("linux", "arm64", f"jellyfin_{JELLYFIN}-arm64", "tar.gz"), ffmpeg("linuxarm64")],
        "linux-musl/amd64": [jellyfin("linux", "amd64-musl", f"jellyfin_{JELLYFIN}-amd64-musl", "tar.gz")],
        "linux-musl/arm64": [jellyfin("linux", "arm64-musl", f"jellyfin_{JELLYFIN}-arm64-musl", "tar.gz")],
        "darwin/amd64": [jellyfin("macos", "amd64", f"jellyfin_{JELLYFIN}-amd64", "tar.xz"), ffmpeg("mac64")],
        "darwin/arm64": [jellyfin("macos", "arm64", f"jellyfin_{JELLYFIN}-arm64", "tar.xz"), ffmpeg("macarm64")],
        "windows/amd64": [jellyfin("windows", "amd64", f"jellyfin_{JELLYFIN}-amd64", "zip")],
    }},
    # Static builds: the same file runs with either C library. There is no
    # headless build for macOS and Windows.
    "qbittorrent": {"version": QBITTORRENT, "platforms": {f"{system}/{arch}": qbittorrent(asset) for arch, asset in qb.items() for system in ("linux", "linux-musl")}},
    "prowlarr": {"version": PROWLARR, "platforms": {
        "linux/amd64": prowlarr("linux-core-x64"), "linux/arm64": prowlarr("linux-core-arm64"), "linux/arm": prowlarr("linux-core-arm"),
        "linux-musl/amd64": prowlarr("linux-musl-core-x64"), "linux-musl/arm64": prowlarr("linux-musl-core-arm64"), "linux-musl/arm": prowlarr("linux-musl-core-arm"),
        "darwin/amd64": prowlarr("osx-core-x64"), "darwin/arm64": prowlarr("osx-core-arm64"), "windows/amd64": prowlarr("windows-core-x64", "zip"),
    }},
    # deno has no build for musl systems; yt-dlp also accepts QuickJS.
    "yt-dlp": {"version": YTDLP, "platforms": {
        "linux/amd64": ytdlp("yt-dlp_linux", deno("x86_64-unknown-linux-gnu"), "linux64"),
        "linux/arm64": ytdlp("yt-dlp_linux_aarch64", deno("aarch64-unknown-linux-gnu"), "linuxarm64"),
        "linux-musl/amd64": ytdlp("yt-dlp_musllinux", quickjs("qjs-linux-x86_64")),
        "linux-musl/arm64": ytdlp("yt-dlp_musllinux_aarch64", quickjs("qjs-linux-aarch64")),
        "darwin/amd64": ytdlp("yt-dlp_macos", deno("x86_64-apple-darwin"), "mac64"),
        "darwin/arm64": ytdlp("yt-dlp_macos", deno("aarch64-apple-darwin"), "macarm64"),
        "windows/amd64": ytdlp("yt-dlp_win", deno("x86_64-pc-windows-msvc"), "win64-clang", "zip"),
        "windows/arm64": ytdlp("yt-dlp_win_arm64", deno("aarch64-pc-windows-msvc"), "winarm64-clang", "zip"),
    }},
}
output = ROOT / "src" / "native_packages.json"
output.write_text(json.dumps(manifest, indent=1) + "\n")
print(output, output.stat().st_size, "bytes")
