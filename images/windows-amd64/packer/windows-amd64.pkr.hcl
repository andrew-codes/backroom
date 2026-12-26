// Windows 11 amd64 disk image for backroom guests on Proxmox, libvirt and Hyper-V.
//
// Packer boots your Windows 11 x64 ISO under QEMU (OVMF UEFI, q35), installs it
// unattended on a SATA disk with an e1000e network card (both inbox, so the
// build needs no virtio driver), installs the backroom guest agent on COM1 and
// shuts down. The result is a qcow2 disk that make-bundle.sh wraps for Proxmox
// and libvirt, or make-hyperv-bundle.sh wraps for Hyper-V. The disk stays on
// your machine: Windows images are licensed software and are never committed or
// distributed.

packer {
  required_version = ">= 1.11.0"

  required_plugins {
    qemu = {
      source  = "github.com/hashicorp/qemu"
      version = ">= 1.1.0"
    }
  }
}

locals {
  // Generic (KMS client setup) install keys. Windows 11 Setup shows the Product
  // key page, and so ignores an otherwise complete answer file, when it has no
  // key. These keys only let Setup proceed: they do not activate Windows. An
  // evaluation edition installs with no key at all.
  generic_product_keys = {
    "Windows 11 Home"                  = "TX9XD-98N7V-6WMQ6-BX7FG-H8Q99"
    "Windows 11 Home N"                = "3KHY7-WNT83-DGQKR-F7HPR-844BM"
    "Windows 11 Pro"                   = "W269N-WFGWX-YVC9B-4J6C9-T83GX"
    "Windows 11 Pro N"                 = "MH37W-N47XK-V7XM9-C7227-GCQG9"
    "Windows 11 Enterprise"            = "NPPR9-FWDCX-D2C8J-H872K-2YT43"
    "Windows 11 Education"             = "NW6C2-QMPVW-D7KKK-3GKT6-VCFB2"
    "Windows 11 Enterprise Evaluation" = ""
  }
  product_key = var.windows_product_key != "" ? var.windows_product_key : local.generic_product_keys[var.windows_image_name]

  // QEMU keeps the variable store template beside its code image: edk2-i386-vars.fd
  // before 11.2, edk2-x86_64-vars.fd in the fix for 11.2, which has none. The copy
  // in this repository has the same content and stands in for it.
  firmware_dir = dirname(var.efi_firmware_code)
  efi_firmware_vars = var.efi_firmware_vars != "" ? var.efi_firmware_vars : concat(
    [for name in ["edk2-x86_64-vars.fd", "edk2-i386-vars.fd"] : "${local.firmware_dir}/${name}" if fileexists("${local.firmware_dir}/${name}")],
    [abspath("${path.root}/../../../internal/qemu/firmware/edk2-x86_64-vars.fd")]
  )[0]

  // The CPU model: the host's own under a hardware accelerator, the configured
  // model under software emulation.
  cpu_model = contains(["kvm", "hvf"], var.accelerator) ? "host" : var.vm_cpu

  // Rendered in memory and attached as a throwaway ISO. Never written to the repo.
  autounattend = templatefile(abspath("${path.root}/answer/autounattend.xml.pkrtpl"), {
    image_name     = var.windows_image_name
    product_key    = local.product_key
    locale         = var.windows_locale
    timezone       = var.windows_timezone
    admin_password = replace(replace(replace(var.build_password, "&", "&amp;"), "<", "&lt;"), ">", "&gt;")
  })

  // The virtio-win ISO is optional. It is a third CD-ROM when given.
  virtio_args = var.virtio_iso_path == "" ? [] : [
    ["-blockdev", "driver=file,node-name=virtio-win-file,filename=${var.virtio_iso_path},read-only=on"],
    ["-blockdev", "driver=raw,node-name=virtio-win,file=virtio-win-file,read-only=on"],
    ["-device", "ide-cd,bus=ide.3,drive=virtio-win"],
  ]
}

source "qemu" "windows_amd64" {
  qemu_binary  = var.qemu_binary
  machine_type = "q35"
  accelerator  = var.accelerator
  cpus         = var.vm_cpus
  memory       = var.vm_memory_mb
  headless     = var.headless
  vnc_port_min = var.vnc_port == 0 ? 5900 : var.vnc_port
  vnc_port_max = var.vnc_port == 0 ? 6000 : var.vnc_port

  efi_boot          = true
  efi_firmware_code = var.efi_firmware_code
  efi_firmware_vars = local.efi_firmware_vars

  disk_size = var.vm_disk_size
  format    = "qcow2"
  // "ide" on a q35 machine is its AHCI controller, that is, a SATA disk:
  // QEMU has no "sata" interface for -drive.
  disk_interface = "ide"
  net_device     = "e1000e"

  iso_url      = var.windows_iso_path
  iso_checksum = var.windows_iso_checksum

  // cdrom0 is the Windows ISO and cdrom1 the answer ISO (Packer's order), both
  // on the q35 machine's AHCI bus, which WinPE reads natively. Never put a
  // "-drive" entry in qemuargs: Packer treats any qemuargs key as a full
  // replacement of its defaults for that key, so a single "-drive" removes the
  // system disk, both ISOs and the UEFI pflash units. Attach extra media with
  // -blockdev and -device.
  //
  // NEVER give a device a bootindex and never add a "-boot" option: QEMU then
  // sends firmware a boot order and edk2 rewrites BootOrder from it on every
  // boot, which drops the "Windows Boot Manager" entry Setup creates on the
  // system disk. Without one, firmware starts the Windows ISO on the first boot
  // ("Press any key to boot from CD or DVD" appears) and keeps Setup's entry.
  qemuargs = concat([
    ["-cpu", local.cpu_model],
    ["-device", "usb-ehci,id=ehci"],
    ["-device", "usb-kbd,bus=ehci.0"],
    ["-device", "usb-tablet,bus=ehci.0"],
    ["-serial", "file:${abspath(var.output_directory)}/serial.log"],
  ], local.virtio_args)

  cd_label = "BKANSWER"
  cd_content = {
    "Autounattend.xml" = local.autounattend
  }
  cd_files = [
    "${path.root}/answer/bootstrap.ps1",
  ]

  // UEFI shows "Press any key to boot from CD or DVD" for about five seconds
  // after the firmware starts the Windows ISO, and the timing varies with host
  // load (software emulation is slow, so the window is easy to miss). Press the
  // up arrow every half second for 30 seconds: one press lands in the prompt.
  // The key must not be able to act on a Setup dialog: the spacebar and Enter
  // press the focused button, and Setup's Cancel button is focused, so a stray
  // press opens "Are you sure you want to quit?". The up arrow only moves focus.
  // Setup restarts the VM several times; with no bootindex above, firmware
  // keeps the Windows Boot Manager entry Setup made, so every restart boots the
  // installed Windows with no typing.
  boot_wait    = "2s"
  boot_command = [join("", [for i in range(60) : "<up><wait500ms>"])]

  communicator   = "winrm"
  winrm_username = "Administrator"
  winrm_password = var.build_password
  winrm_use_ssl  = false
  winrm_insecure = true
  winrm_timeout  = var.winrm_timeout

  // Packer sends this over WinRM, so WinRM Basic auth and the Administrator
  // account must still work here. Shutdown-Image.ps1 schedules the lockdown
  // (Lock-BuildAccess.ps1) to run after this call returns, then starts the
  // shutdown. Closing WinRM in a provisioner makes this call fail with 401.
  shutdown_command = "powershell -NoProfile -ExecutionPolicy Bypass -File C:\\backroom\\Shutdown-Image.ps1"
  shutdown_timeout = "60m"

  vm_name          = "windows-amd64.qcow2"
  output_directory = var.output_directory
}

build {
  name    = "windows-amd64"
  sources = ["source.qemu.windows_amd64"]

  provisioner "file" {
    source      = var.agent_binary
    destination = "C:/Windows/Temp/backroom-agent.exe"
  }

  // The scripts every Windows image shares (Install-Agent.ps1, the shutdown
  // lockdown) come from the arm64 directory; the amd64 directory then adds or
  // replaces the ones that differ (the UEFI fallback loader name, the checks).
  provisioner "file" {
    source      = "${path.root}/../../windows-arm64/scripts/"
    destination = "C:/Windows/Temp/backroom/"
  }

  provisioner "file" {
    source      = "${path.root}/../scripts/"
    destination = "C:/Windows/Temp/backroom/"
  }

  // A guest must never update or restart on its own: a restart closes the
  // agent channel in the middle of exec or cp. It runs first, so the rest of
  // the build runs with automatic updates off too.
  provisioner "powershell" {
    inline = [
      "& 'C:/Windows/Temp/backroom/Disable-AutomaticUpdates.ps1'",
    ]
  }

  // A guest nobody types into must not turn its display off: a screenshot of it
  // would be black.
  provisioner "powershell" {
    inline = [
      "& 'C:/Windows/Temp/backroom/Disable-DisplayTimeout.ps1'",
    ]
  }

  provisioner "powershell" {
    inline = [
      "& 'C:/Windows/Temp/backroom/Install-Agent.ps1' -AgentPath 'C:/Windows/Temp/backroom-agent.exe' -Channel com1",
    ]
  }

  provisioner "windows-restart" {
    restart_timeout = "90m"
  }

  provisioner "powershell" {
    inline = [
      "& 'C:/Windows/Temp/backroom/Test-ImageContents.ps1'",
    ]
  }

  // Removes build leftovers. WinRM and the build account stay open until
  // shutdown_command: Packer needs them for its own shutdown call.
  provisioner "powershell" {
    inline = [
      "& 'C:/backroom/Complete-Image.ps1'",
    ]
  }
}
