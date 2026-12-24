---
title: Getting started on Windows
order: 3
---

# Getting started on Windows

This guide builds images for Windows 11 and Linux, runs guests with Hyper-V and WSL 2, and removes the guests and their files. Run one guest at a time. Hyper-V is the default backend; WSL 2 is an alternative for Linux without a display.

## What you need

- An x64 Windows 10 or 11 Pro, Enterprise or Education PC with virtualization enabled, Hyper-V and WSL 2. Follow Microsoft's [Hyper-V setup](https://learn.microsoft.com/en-us/windows-server/virtualization/hyper-v/get-started/install-hyper-v) and [WSL installation](https://learn.microsoft.com/en-us/windows/wsl/install) if needed. Restart when Windows asks.
- Git, [Go](https://go.dev/doc/install), Docker Desktop with Linux containers, and a WSL Ubuntu distribution. The Linux Hyper-V image build also needs `make` and `qemu-img` inside Ubuntu. Follow the tools' installation instructions before continuing.
- A local disk with at least 120 GB free for this walkthrough, including 60 GB of working space and 60 GB left free. Downloads are about 10 GB, excluding build packages.
- A Windows 11 x64 ISO from [Microsoft](https://www.microsoft.com/software-download/windows11). Each Windows guest needs its own Windows licence. Do not publish Windows images.
- Windows PowerShell 5.1 started with **Run as administrator**. The Windows image build, Hyper-V ports and shared folders need administrator rights. Hyper-V Administrators alone is not enough for shares.

The commands below use a new `backroom-demo` folder in your profile. Do not use an existing folder: cleanup removes it. Keep this PowerShell open throughout.

## Install

Download the Windows x64 archive and checksums from the [release page](https://github.com/andrew-codes/backroom/releases/tag/v1.3.0). The executable is unsigned, so Windows may show a warning. Check the checksum before extracting it. Use a newer release only with its matching source and checksum file.

```powershell
$version = '1.3.0'
$demo = Join-Path $env:USERPROFILE 'backroom-demo'
& {
$ErrorActionPreference = 'Stop'
if (Test-Path $demo) { throw "Choose a new folder: $demo already exists" }
New-Item -ItemType Directory $demo | Out-Null
Set-Location $demo
$base = "https://github.com/andrew-codes/backroom/releases/download/v$version"
$zip = "backroom_${version}_windows_amd64.zip"
Invoke-WebRequest "$base/$zip" -OutFile $zip
Invoke-WebRequest "$base/checksums.txt" -OutFile checksums.txt
$expected = ((Get-Content checksums.txt | Where-Object { $_ -match "  $zip$" }) -split '\s+')[0]
if (-not $expected -or (Get-FileHash $zip -Algorithm SHA256).Hash -ne $expected) { throw 'Checksum mismatch' }
Expand-Archive $zip -DestinationPath bin
$exe = Get-ChildItem bin -Filter backroom.exe -Recurse | Select-Object -First 1
if (-not $exe) { throw 'backroom.exe is missing from the archive' }
$env:PATH = "$($exe.Directory.FullName);$env:PATH"
backroom version
}
```

The archive has the host executable, not the image builder or guest agent. Get the matching source and build the Windows agent:

```powershell
git clone --config core.autocrlf=false --depth 1 --branch "v$version" https://github.com/andrew-codes/backroom.git source
Set-Location source
$env:GOOS = 'windows'; $env:GOARCH = 'amd64'; $env:CGO_ENABLED = '0'
go build -trimpath -o bin\backroom-agent-amd64.exe .\cmd\backroom-agent
Remove-Item Env:GOOS, Env:GOARCH, Env:CGO_ENABLED
Set-Location $demo
```

## Check the PC

```powershell
git --version
go version
wsl --status
Get-WindowsOptionalFeature -Online -FeatureName Microsoft-Hyper-V-All
backroom doctor
```

Resolve the relevant doctor errors before continuing. WSL needs its own Ubuntu distribution for the Linux Hyper-V build; `wsl --list --verbose` shows what is installed. Docker Desktop must be running with its WSL integration enabled for that distribution.

Set a separate image and VM store. Hyper-V's SYSTEM service needs access to it. The explicit ten-minute timeout also allows a slow Windows guest time to boot.

```powershell
$env:BACKROOM_HOME = Join-Path $demo 'state'
New-Item -ItemType Directory $env:BACKROOM_HOME | Out-Null
icacls $env:BACKROOM_HOME /grant '*S-1-5-18:(OI)(CI)F'
$env:BACKROOM_BOOT_TIMEOUT = '10m'
```

## Windows 11 image

Download the ISO yourself, then set `$iso` to its local path. The builder defaults to Windows 11 Pro; use `-Edition` if your ISO names another edition. It prints the available names when the requested edition is absent. The output folder must be a new or empty folder on a local fixed drive.

```powershell
$iso = 'C:\path\to\Win11_x64.iso'
Set-Location "$demo\source"
powershell -ExecutionPolicy Bypass -File images\windows-amd64\Build-HyperVImage.ps1 -IsoPath $iso -AgentPath bin\backroom-agent-amd64.exe -OutputDirectory "$demo\windows-image" -Check
powershell -ExecutionPolicy Bypass -File images\windows-amd64\Build-HyperVImage.ps1 -IsoPath $iso -AgentPath bin\backroom-agent-amd64.exe -OutputDirectory "$demo\windows-image"
Set-Location $demo
backroom image import .\windows-image\windows-amd64.tar.gz win11:1
```

The image builder uses a temporary VM and deletes it after the build. It turns off automatic Windows updates in the image; maintain and rebuild the image as described in [Windows Update](../images/windows-amd64.md#windows-update). For build options, failures and cleanup, see [the Windows image guide](../images/windows-amd64.md#build-the-image-on-a-windows-pc-with-hyper-v).

## Linux image for WSL 2

Ubuntu publishes a root filesystem archive; this route does not need Docker. The outer archive contains the root filesystem and the manifest backroom expects.

```powershell
New-Item -ItemType Directory wsl-image | Out-Null
Invoke-WebRequest 'https://cloud-images.ubuntu.com/wsl/releases/noble/current/ubuntu-noble-wsl-amd64-wsl.rootfs.tar.gz' -OutFile wsl-image\rootfs.tar.gz
'{"schema":1,"arch":"amd64","os":"linux","disk":"rootfs.tar.gz","disk_format":"rootfs"}' | Set-Content -Encoding Ascii wsl-image\manifest.json
tar -czf wsl-ubuntu.tar.gz -C wsl-image manifest.json rootfs.tar.gz
backroom image import .\wsl-ubuntu.tar.gz ubuntu:wsl
```

WSL shares a kernel and network with other distros. It is not a security boundary for untrusted code, and it has no backroom screenshot or input device. See [Linux guests on Windows](../backends/wsl2.md).

## Linux image for Hyper-V

> **Untested:** the steps for the Linux guest on Hyper-V, from building the image to removing the guest, have not been run from start to finish. The Windows 11 and WSL 2 parts of this guide are not affected. Expect to adjust the Linux steps.

The Debian disk builder runs in a privileged Linux container, then `qemu-img` converts the disk to VHDX. Its image includes Hyper-V integration daemons and the kernel CIFS driver for ports and shares. The image recipe is in the current source, not the v1.3.0 archive. Obtain the current source separately:

```powershell
git clone --config core.autocrlf=false https://github.com/andrew-codes/backroom.git linux-source
wsl -d Ubuntu -- bash -lc 'sudo apt-get update && sudo apt-get install -y make qemu-utils golang-go'
wsl -d Ubuntu --cd "$demo\linux-source" -- make linux-amd64-hyperv-image
backroom image import .\linux-source\bin\linux-amd64-hyperv-image.tar.gz debian:hyperv
```

Use your distribution's name instead of `Ubuntu` if `wsl --list --verbose` shows a different name. Install the Go version required by `linux-source/go.mod` if the distribution's package is older. The build needs Docker available to that WSL distribution. The command downloads Debian packages and can take several minutes.

## Define and run guests

Create a definition for each guest in the demo folder. These examples use names `win-demo`, `wsl-demo` and `linux-demo`; choose unused names if another backroom guest has one. Do not start the next guest until you have stopped the previous one.

```powershell
@'
version: 1
name: win-demo
image: { name: win11, tag: "1" }
resources: { cpus: 2, memory: 4GiB }
'@ | Set-Content -Encoding Ascii win.yaml
@'
version: 1
name: wsl-demo
backend: wsl2
image: { name: ubuntu, tag: wsl }
'@ | Set-Content -Encoding Ascii wsl.yaml
New-Item -ItemType Directory share | Out-Null
'hello from the host' | Set-Content share\hello.txt
@'
version: 1
name: linux-demo
image: { name: debian, tag: hyperv }
resources: { cpus: 2, memory: 4GiB, disk: 4GiB }
mounts:
  - source: ./share
    target: /work
    mode: share
ports:
  - host: 18080
    guest: 8080
provision:
  - name: web-tools
    run: apt-get update && apt-get install -y python3
'@ | Set-Content -Encoding Ascii linux.yaml
```

Each demo guest asks Hyper-V for 4 GiB of memory, and WSL 2 and Docker Desktop can hold a large share of the PC's memory after the image build. Check free memory before you start the first Hyper-V guest, and again before the Linux one:

```powershell
Get-CimInstance Win32_OperatingSystem | Select-Object @{ n = 'FreeGiB'; e = { [math]::Round($_.FreePhysicalMemory / 1MB, 1) } }
```

If it shows less than about 5 GiB, stop only workloads you started and can safely interrupt, such as a WSL distribution you created for this guide (`wsl --terminate <name>`), then check again.

Check each definition with `backroom -c win.yaml config validate` and `backroom -c win.yaml doctor`, substituting the other filenames. Then start Windows:

```powershell
backroom -c win.yaml up
backroom exec win-demo -- cmd /c ver
'hello from Windows' | Set-Content hello.txt
backroom cp .\hello.txt 'win-demo:C:\Windows\Temp\hello.txt'
backroom cp 'win-demo:C:\Windows\Temp\hello.txt' .\hello-back.txt
backroom screenshot win-demo --file win.png
backroom input key win-demo enter
backroom -c win.yaml down
```

If the Windows screenshot is black after the display has been idle, input wakes it; take another screenshot. Let a guest restart finish before sending the next command. Copies over Hyper-V COM1 are slow, so use small files.

Try the WSL guest:

```powershell
backroom -c wsl.yaml up
backroom exec wsl-demo -- uname -a
backroom -c wsl.yaml down
```

Check free memory again before the Linux Hyper-V guest, as described before the Windows guest.

> **Untested:** this Linux Hyper-V guest step has not been run from start to finish.

Start the Linux Hyper-V guest and check both the shared file and the TCP forward. The provision step installs Python inside this disposable guest.

```powershell
backroom -c linux.yaml up
backroom exec linux-demo -- cat /work/hello.txt
backroom exec linux-demo -- systemd-run --unit=demo-http --working-directory=/work python3 -m http.server 8080
Invoke-WebRequest http://127.0.0.1:18080/hello.txt -UseBasicParsing | Select-Object -ExpandProperty Content
backroom screenshot linux-demo --file linux.png
backroom input key linux-demo enter
```

The response should be `hello from the host`. A share exposes the host folder to the guest; do not put secrets in it. Hyper-V creates a temporary share user, firewall rule and port proxy, and removes them with `down`.

## Snapshot and clean up

A snapshot holds disk state, not memory. `--stop` powers off the guest. The current Hyper-V backend can fail to restart that same VM after a snapshot with an access error; see [Hyper-V snapshots](../backends/index.md#windows-hyper-v). Delete the disposable guest when finished.

```powershell
backroom -c linux.yaml snapshot create first --stop
backroom -c linux.yaml snapshot ls
backroom -c linux.yaml snapshot rm first
backroom -c linux.yaml down
backroom ls
wsl --list --verbose
```

Check that the three demo guests are gone before deleting the store. `down` deletes each guest and its disk, not the imported images. Stop and remove any remaining demo guest first; do not remove another user's guest. Close programs using the demo folder, then:

```powershell
Set-Location $env:USERPROFILE
Remove-Item -Recurse -Force $demo
Remove-Item Env:BACKROOM_HOME, Env:BACKROOM_BOOT_TIMEOUT
```

This removes the downloaded archive, source, images, snapshots and screenshots in the demo folder. It does not uninstall the prerequisites, delete your ISO, or remove Windows event logs. Close this PowerShell to discard its temporary PATH change.

## Troubleshooting

- **Doctor reports Hyper-V or WSL missing:** follow the Microsoft setup links above and restart when requested. Windows Home does not include the Hyper-V role.
- **Access denied on a VHDX:** use an administrator PowerShell and ensure SYSTEM can access the state and image build folders. See [Hyper-V requirements](../backends/index.md#windows-hyper-v).
- **Build cannot find the ISO edition:** pass its listed name with `-Edition`. A pre-mounted ISO is left mounted. See the [image builder's failure notes](../images/windows-amd64.md#if-it-fails).
- **A guest fails with "Unable to allocate ... MB of RAM" (`0x800705AA`):** Free memory by stopping workloads you can safely interrupt, as described before the Linux guest, and try again. You can lower `memory` for the Linux demo guest; keep the Windows 11 guest at 4 GiB or more.
- **Port or share fails:** check that the Default Switch gives the guest an IPv4 address, the IP Helper service runs, and the host port is free. The Linux image needs `hv_kvp_daemon` and the kernel CIFS driver.
- **Guest agent does not answer:** wait for boot or restart to finish and retry. `BACKROOM_BOOT_TIMEOUT` changes the boot wait, not the result of a failed guest command.
