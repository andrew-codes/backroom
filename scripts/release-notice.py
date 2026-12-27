"""Append the Go notices for the binaries in one release archive."""

import json
from pathlib import Path
import re
import subprocess
import sys


ROOT = Path(__file__).resolve().parents[1]
LICENSE = r"licen[cs]e|copying|unlicense"
NOTICE = re.compile(rf"(?:{LICENSE}|copyright|notice|patents)(?:[._-].+)?", re.I)


def go(*args):
    result = subprocess.run(["go", *args], cwd=ROOT, capture_output=True, text=True)
    if result.returncode:
        raise ValueError(result.stderr.strip() or result.stdout.strip() or f"go {args[0]} failed")
    return result.stdout


def go_objects(*args):
    # Both go version and go mod download print a stream of JSON objects.
    remaining = go(*args).lstrip()
    decoder = json.JSONDecoder()
    while remaining:
        item, end = decoder.raw_decode(remaining)
        yield item
        remaining = remaining[end:].lstrip()


def notice_files(directory):
    return sorted(
        path for path in directory.rglob("*")
        if NOTICE.fullmatch(path.name) and path.is_file()
    )


def go_license(goroot):
    # Homebrew's GOROOT is the libexec folder of its Go package, and Homebrew moves
    # LICENSE up to the package folder. Above any other GOROOT, a LICENSE can belong
    # to another program.
    places = [goroot / "LICENSE"]
    if goroot.name == "libexec":
        places.append(goroot.parent / "LICENSE")
    for path in places:
        if path.is_file():
            return path
    raise ValueError(f"no Go license at {' or '.join(map(str, places))}")


def write_notice(title, directory, files):
    out = sys.stdout.buffer
    out.write(f"\n{'-' * 80}\n{title}\n".encode())
    for path in files:
        # A Go license above GOROOT keeps its plain name, so every Go install of one
        # version gives the same archive bytes.
        name = path.relative_to(directory).as_posix() if path.is_relative_to(directory) else path.name
        out.write(f"\n{name}\n\n".encode())
        text = path.read_bytes()
        if not text.strip():
            raise ValueError(f"{title}: empty {name}")
        out.write(text)
        if not text.endswith(b"\n"):
            out.write(b"\n")


def append_notices(binaries):
    env = json.loads(go("env", "-json", "GOROOT", "GOVERSION"))
    goroot = Path(env["GOROOT"])
    version = env["GOVERSION"]
    modules = {}
    for binary in binaries:
        info, = go_objects("version", "-m", "-json", str(Path(binary).resolve()))
        if info["GoVersion"] != version:
            raise ValueError(f"{binary} was built with {info['GoVersion']}, but the Go toolchain is {version}")
        for dep in info.get("Deps", []):
            source = dep.get("Replace", dep)
            if not source.get("Version"):
                raise ValueError(f"{dep['Path']}: cannot package a local module replacement")
            ref = f"{source['Path']}@{source['Version']}"
            if modules.setdefault(ref, source.get("Sum")) != source.get("Sum"):
                raise ValueError(f"{ref}: the binaries disagree on the module checksum")

    vendor_notices = notice_files(goroot / "src" / "vendor")
    write_notice(f"Go toolchain {version}", goroot, [go_license(goroot), goroot / "PATENTS", *vendor_notices])
    if not modules:
        return

    downloads = {
        f"{item['Path']}@{item['Version']}": item
        for item in go_objects("mod", "download", "-json", *sorted(modules))
    }
    for ref, checksum in sorted(modules.items()):
        item = downloads.get(ref, {})
        if not item.get("Dir") or (checksum and item.get("Sum") != checksum):
            raise ValueError(f"{ref}: cannot locate the module source used to build this release")
        directory = Path(item["Dir"])
        files = notice_files(directory)
        if not any(path.parent == directory and re.fullmatch(rf"(?:{LICENSE})(?:[._-].+)?", path.name, re.I)
                   for path in files):
            raise ValueError(f"{ref}: no upstream license file at the module root")
        write_notice(f"Go module {ref}", directory, files)


if __name__ == "__main__":
    try:
        append_notices(sys.argv[1:])
    except (ValueError, OSError) as error:
        sys.exit(f"release-notice: {error}")
