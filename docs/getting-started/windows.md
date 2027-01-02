---
title: Getting started on Windows
order: 3
---

# Getting started on Windows

This guide installs backroom on a Windows PC, builds images, and runs Windows 11 and Linux guests with Hyper-V and WSL 2. Hyper-V is the default backend. WSL 2 is an alternative for Linux without a display. Run one guest at a time.

## At a glance

You do steps 1 to 4 once. After that, only step 5 repeats.

| Step | How often | Rough time and size |
| --- | --- | --- |
| [1. Install](#1-install-once-per-computer) | Once per computer | A winget or Chocolatey install, or a 4 MB archive, then a source clone and an agent build |
| [2. Check the host](#2-check-the-host-once-per-computer) | Once per computer | Under a minute |
| [3. Build or import an image](#3-build-or-import-an-image-once-per-image) | Once per image | Windows 11: about 20 minutes and a 7.4 GiB archive. Linux: several minutes |
| [4. Define a guest](#4-define-a-guest-once-per-project) | Once per project | A few minutes of editing |
| [5. Run it](#5-run-it-every-time) | Every time | A Windows 11 guest starts in about a minute |

Plan for about 10 GB of downloads and 120 GB of free disk if you follow every guest.

## What you need

- An x64 Windows 10 or 11 Pro, Enterprise or Education PC with virtualization enabled, Hyper-V and WSL 2. Follow Microsoft's [Hyper-V setup](https://learn.microsoft.com/en-us/windows-server/virtualization/hyper-v/get-started/install-hyper-v) and [WSL installation](https://learn.microsoft.com/en-us/windows/wsl/install) if needed. Restart when Windows asks.
- Git, [Go](https://go.dev/doc/install), Docker Desktop with Linux containers, and a WSL Ubuntu distribution. The Linux Hyper-V image build also needs `make` and `qemu-img` inside Ubuntu. Follow the tools' installation instructions before continuing.
- A local disk with at least 120 GB free for this walkthrough, including 60 GB of working space and 60 GB left free. Downloads are about 10 GB, excluding build packages.
- A Windows 11 x64 ISO from [Microsoft](https://www.microsoft.com/software-download/windows11). Each Windows guest needs its own Windows licence. Do not publish Windows images.
- Windows PowerShell 5.1 started with **Run as administrator**. The Windows image build, Hyper-V ports and shared folders need administrator rights. Hyper-V Administrators alone is not enough for shares.
- winget or [Chocolatey](https://chocolatey.org/install), if you use that package manager in step 1.

The commands below use a new `backroom-demo` folder in your profile. Do not use an existing folder: cleanup removes it. Keep this PowerShell open throughout.

## 1. Install (once per computer)

Install with winget, with Chocolatey, or from the release archive if you prefer to manage the files yourself. Use one of the three.

### With winget

In the administrator Windows PowerShell 5.1, install from the [winget community repository](https://github.com/microsoft/winget-pkgs/tree/master/manifests/a/andrew-codes/backroom). Winget puts `backroom` on your `PATH`.

```powershell
winget install --id andrew-codes.backroom --exact --source winget
backroom version
```

Update it later with `winget upgrade --id andrew-codes.backroom --exact --source winget`, and remove it with `winget uninstall --id andrew-codes.backroom --exact --source winget`.

If `backroom` is not found, close the PowerShell, open a new administrator Windows PowerShell 5.1 and run `backroom version` again. Then make the demo folder, and go on to [Get the matching source](#get-the-matching-source):

```powershell
$demo = Join-Path $env:USERPROFILE 'backroom-demo'
if (Test-Path $demo) { throw "Choose a new folder: $demo already exists" }
New-Item -ItemType Directory $demo | Out-Null
Set-Location $demo
```

### With Chocolatey

In the administrator PowerShell, install from the [Chocolatey community repository](https://community.chocolatey.org/packages/backroom). Chocolatey puts `backroom` on your `PATH`.

```powershell
choco install backroom
backroom version
```

If `backroom` is not found, close the PowerShell, open a new one as administrator and run `backroom version` again. Then make the demo folder, and go on to [Get the matching source](#get-the-matching-source):

```powershell
$demo = Join-Path $env:USERPROFILE 'backroom-demo'
if (Test-Path $demo) { throw "Choose a new folder: $demo already exists" }
New-Item -ItemType Directory $demo | Out-Null
Set-Location $demo
```

### From the release archive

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

### Get the matching source

The archive, the winget package and the Chocolatey package have the host executable, not the image builder or guest agent. Get the source at the tag for the version you installed and build the Windows agent. Run this in the demo folder:

```powershell
$version = (backroom version).Split(' ')[1]
git clone --config core.autocrlf=false --depth 1 --branch "v$version" https://github.com/andrew-codes/backroom.git source
Set-Location source
$env:GOOS = 'windows'; $env:GOARCH = 'amd64'; $env:CGO_ENABLED = '0'
go build -trimpath -o bin\backroom-agent-amd64.exe .\cmd\backroom-agent
Remove-Item Env:GOOS, Env:GOARCH, Env:CGO_ENABLED
Set-Location $demo
```

## 2. Check the host (once per computer)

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

The environment variables last only as long as this PowerShell.

## 3. Build or import an image (once per image)

> [!NOTE]
> Each guest has its own build steps. Follow only the ones you need, in the same PowerShell. Each page brings you back to step 4.
>
> - [Windows 11 on Hyper-V](../images/windows-amd64.md#build-on-a-windows-pc)
> - [Linux on Hyper-V](../images/linux-amd64-disk.md#build-on-a-windows-pc)
> - [Linux on WSL 2](../backends/wsl2.md#build-on-a-windows-pc)

An image stays in the local store after you delete its guests, so you build it once. If you already have an image bundle, import it:

```powershell
backroom image import <archive> <name>:<tag>
```

List the images you have:

```powershell
backroom image ls
```

## 4. Define a guest (once per project)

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

Check each definition you use with `backroom -c win.yaml config validate` and `backroom -c win.yaml doctor`, substituting the other filenames.

## 5. Run it (every time)

Start here each time, in Windows PowerShell run as administrator. These lines set up a new PowerShell, and do no harm in the one you already have. If you installed with winget or Chocolatey, skip the two lines marked as archive-only. Both put `backroom` on your `PATH`:

```powershell
$demo = Join-Path $env:USERPROFILE 'backroom-demo'
$exe = Get-ChildItem "$demo\bin" -Filter backroom.exe -Recurse | Select-Object -First 1   # archive install only
$env:PATH = "$($exe.Directory.FullName);$env:PATH"   # archive install only
$env:BACKROOM_HOME = Join-Path $demo 'state'
$env:BACKROOM_BOOT_TIMEOUT = '10m'
Set-Location $demo
```

Skip the commands for a guest you did not build.

Each demo guest asks Hyper-V for 4 GiB of memory, and WSL 2 and Docker Desktop can hold a large share of the PC's memory after the image build. Check free memory before you start the first Hyper-V guest, and again before the Linux one:

```powershell
Get-CimInstance Win32_OperatingSystem | Select-Object @{ n = 'FreeGiB'; e = { [math]::Round($_.FreePhysicalMemory / 1MB, 1) } }
```

If it shows less than about 5 GiB, stop only workloads you started and can safely interrupt, such as a WSL distribution you created for this guide (`wsl --terminate <name>`), then check again.

Start the Windows 11 guest:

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

### Take a snapshot

A snapshot holds disk state, not memory. `--stop` powers off the guest. The current Hyper-V backend can fail to restart that same VM after a snapshot with an access error; see [Hyper-V snapshots](../backends/index.md#windows-hyper-v).

```powershell
backroom -c linux.yaml snapshot create first --stop
backroom -c linux.yaml snapshot ls
backroom -c linux.yaml snapshot rm first
```

### Stop the Linux guest

Delete the guest when you are done. The next run starts a new one from the image:

```powershell
backroom -c linux.yaml down
```

## Clean up

Step 5 deletes each demo guest. List what is left:

```powershell
backroom ls
wsl --list --verbose
```

Check that the three demo guests are gone before deleting the store. `down` deletes each guest and its disk, not the imported images. Stop and remove any remaining demo guest first; do not remove another user's guest. Close programs using the demo folder, then:

```powershell
Set-Location $env:USERPROFILE
Remove-Item -Recurse -Force $demo
Remove-Item Env:BACKROOM_HOME, Env:BACKROOM_BOOT_TIMEOUT
```

This removes the downloaded archive (if you used it), source, images, snapshots and screenshots in the demo folder. It does not uninstall the prerequisites, delete your ISO, or remove Windows event logs. If you installed from the release archive, close this PowerShell to discard its temporary PATH change. If you installed with winget, remove backroom with `winget uninstall --id andrew-codes.backroom --exact --source winget`. If you installed with Chocolatey, use `choco uninstall backroom`.

## Troubleshooting

- **Doctor reports Hyper-V or WSL missing:** follow the Microsoft setup links above and restart when requested. Windows Home does not include the Hyper-V role.
- **Access denied on a VHDX:** use an administrator PowerShell and ensure SYSTEM can access the state and image build folders. See [Hyper-V requirements](../backends/index.md#windows-hyper-v).
- **Build cannot find the ISO edition:** pass its listed name with `-Edition`. A pre-mounted ISO is left mounted. See the [image builder's failure notes](../images/windows-amd64.md#if-it-fails).
- **A guest fails with "Unable to allocate ... MB of RAM" (`0x800705AA`):** Free memory by stopping workloads you can safely interrupt, as described in [step 5](#5-run-it-every-time), and try again. You can lower `memory` for the Linux demo guest; keep the Windows 11 guest at 4 GiB or more.
- **Port or share fails:** check that the Default Switch gives the guest an IPv4 address, the IP Helper service runs, and the host port is free. The Linux image needs `hv_kvp_daemon` and the kernel CIFS driver.
- **Guest agent does not answer:** wait for boot or restart to finish and retry. `BACKROOM_BOOT_TIMEOUT` changes the boot wait, not the result of a failed guest command.
