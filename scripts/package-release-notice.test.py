"""Check the notices against the Go programs read back from each archive."""

import os
from pathlib import Path
import subprocess
import sys
import tarfile
import zipfile


ROOT = Path(__file__).resolve().parents[1]


def go(*args):
    return subprocess.check_output(["go", *args], cwd=ROOT, text=True)


def linked_modules(binary):
    modules = []
    for line in go("version", "-m", str(binary)).splitlines():
        fields = line.strip().split("\t")
        if fields[0] == "dep":
            modules.append((fields[1], fields[2]))
        elif fields[0] == "=>":
            modules[-1] = (fields[1], fields[2])
    return set(modules)


def installed_go():
    """The Go in use: its GOROOT and its license, which Homebrew keeps one folder up."""
    goroot = Path(go("env", "GOROOT").strip())
    license_file = next(d / "LICENSE" for d in (goroot, goroot.parent) if (d / "LICENSE").is_file())
    text = license_file.read_bytes()
    assert b"The Go Authors" in text, f"{license_file} is not Go's license"
    return goroot, text


def check(directory, version, scratch):
    goroot, go_license = installed_go()
    go_version = go("env", "GOVERSION").strip()
    carried = (ROOT / "NOTICE").read_bytes()
    for os in ("darwin", "linux", "windows"):
        for arch in ("amd64", "arm64"):
            name = f"backroom_{version}_{os}_{arch}"
            names = ["backroom.exe" if os == "windows" else "backroom"]
            if (os, arch) == ("darwin", "arm64"):
                names.extend(["backroom-vzhost", "backroom-agent"])
            if os == "windows":
                with zipfile.ZipFile(directory / f"{name}.zip") as archive:
                    notice = archive.read(f"{name}/NOTICE")
                    programs = [archive.read(f"{name}/{p}") for p in names]
            else:
                with tarfile.open(directory / f"{name}.tar.gz") as archive:
                    notice = archive.extractfile(f"{name}/NOTICE").read()
                    programs = [archive.extractfile(f"{name}/{p}").read() for p in names]

            modules = set()
            for filename, program in zip(names, programs):
                binary = scratch / filename
                binary.write_bytes(program)
                binary.chmod(0o755)
                modules.update(linked_modules(binary))
            expected = sorted(f"Go module {path}@{ver}".encode() for path, ver in modules)
            found = [line for line in notice.splitlines() if line.startswith(b"Go module ")]
            assert found == expected, f"{name}: NOTICE module versions differ from the archived programs"
            assert notice.startswith(carried), f"{name}: NOTICE lost the carried files' licenses"
            assert f"\nGo toolchain {go_version}\n".encode() in notice, f"{name}: Go version is missing"
            # The golang.org/x modules carry the same license text as Go, so only Go's own
            # section shows that Go's license is there.
            section = notice.split(f"\nGo toolchain {go_version}\n".encode())[1].split(b"\nGo module ")[0]
            for filename, text in (("LICENSE", go_license), ("PATENTS", (goroot / "PATENTS").read_bytes())):
                assert f"\n{filename}\n\n".encode() + text in section, f"{name}: Go {filename} is missing"
            # Assert exact upstream bytes for a module LICENSE, an Apache NOTICE,
            # and a nested license for code built into the zstd package.
            for path, filename in [
                ("gopkg.in/yaml.v3", "LICENSE"),
                ("github.com/docker/cli", "NOTICE"),
                ("github.com/klauspost/compress", "zstd/internal/xxhash/LICENSE.txt"),
            ]:
                if any(module == path for module, _ in modules):
                    source = Path(go("list", "-m", "-f", "{{.Dir}}", path).strip()) / filename
                    assert source.read_bytes() in notice, f"{name}: {path} {filename} is missing"
            print(f"ok   {name} NOTICE covers Go and {len(modules)} linked modules")


def check_license_places(scratch):
    """The notice has Go's own license wherever Go keeps it, and packaging stops when there is none.

    The need behind it: packaging works with Homebrew's Go, and never skips a missing license.
    """
    goroot, go_license = installed_go()
    other = (ROOT / "LICENSE").read_bytes()
    layouts = [
        # GOROOT's folder name, the LICENSE in it, the LICENSE above it, the license in the notice
        ("libexec", None, go_license, go_license),  # Homebrew
        ("libexec", go_license, None, go_license),
        ("libexec", go_license, other, go_license),
        ("libexec", None, None, None),
        ("go", go_license, None, go_license),
        ("go", go_license, other, go_license),
        ("go", None, other, None),
        ("go", None, None, None),
    ]
    for number, (folder, inside, above, want) in enumerate(layouts):
        root = scratch / f"go-layout-{number}" / folder
        (root / "src").mkdir(parents=True)
        for shared in ("PATENTS", "src/vendor"):
            (root / shared).symlink_to(goroot / shared)
        for directory, text in ((root, inside), (root.parent, above)):
            if text:
                (directory / "LICENSE").write_bytes(text)
        # The go command takes GOROOT from the environment only while it does not switch toolchains.
        env = {**os.environ, "GOROOT": str(root), "GOTOOLCHAIN": "local",
               "PATH": f"{goroot / 'bin'}{os.pathsep}{os.environ['PATH']}"}
        run = subprocess.run([sys.executable, str(ROOT / "scripts" / "release-notice.py")], env=env, capture_output=True)
        case = f"GOROOT {folder}, LICENSE in it: {bool(inside)}, above it: {bool(above)}"
        if want:
            assert run.returncode == 0, f"{case}: {run.stderr.decode()}"
            assert b"\nLICENSE\n\n" + want in run.stdout, f"{case}: Go's license is missing"
            assert other not in run.stdout, f"{case}: the notice has another program's license"
        else:
            assert run.returncode != 0, f"{case}: a missing Go license did not stop packaging"
            assert f"no Go license at {root / 'LICENSE'}".encode() in run.stderr, f"{case}: {run.stderr.decode()}"
    print(f"ok   Go's license is found, or its absence stops packaging, in {len(layouts)} Go layouts")


if __name__ == "__main__":
    check(Path(sys.argv[1]), sys.argv[2], Path(sys.argv[3]))
    check_license_places(Path(sys.argv[3]))
