"""Check the notices against the Go programs read back from each archive."""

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


def check(directory, version, scratch):
    goroot = Path(go("env", "GOROOT").strip())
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
            for filename in ("LICENSE", "PATENTS"):
                assert (goroot / filename).read_bytes() in notice, f"{name}: Go {filename} is missing"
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


if __name__ == "__main__":
    check(Path(sys.argv[1]), sys.argv[2], Path(sys.argv[3]))
