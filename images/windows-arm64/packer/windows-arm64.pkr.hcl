// Windows 11 ARM64 disk image for backroom guests on Apple silicon.
//
// Packer boots your Windows 11 ARM64 ISO under QEMU with the hvf accelerator,
// installs it unattended with the virtio-win drivers, installs the backroom
// guest agent and shuts down. The result is a qcow2 disk that
// make-bundle.sh wraps into an image bundle. The disk stays on your machine:
// Windows images are licensed software and are never committed or distributed.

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
  // key. These keys only let Setup proceed: they do not activate Windows.
  generic_product_keys = {
    "Windows 11 Home"       = "TX9XD-98N7V-6WMQ6-BX7FG-H8Q99"
    "Windows 11 Home N"     = "3KHY7-WNT83-DGQKR-F7HPR-844BM"
    "Windows 11 Pro"        = "W269N-WFGWX-YVC9B-4J6C9-T83GX"
    "Windows 11 Pro N"      = "MH37W-N47XK-V7XM9-C7227-GCQG9"
    "Windows 11 Enterprise" = "NPPR9-FWDCX-D2C8J-H872K-2YT43"
    "Windows 11 Education"  = "NW6C2-QMPVW-D7KKK-3GKT6-VCFB2"
  }
  product_key = var.windows_product_key != "" ? var.windows_product_key : local.generic_product_keys[var.windows_image_name]

  // QEMU 11.2 renamed edk2-arm-vars.fd to edk2-aarch64-vars.fd and left its content as it was.
  homebrew_vars_before_11_2 = "/opt/homebrew/share/qemu/edk2-arm-vars.fd"
  homebrew_vars             = fileexists(local.homebrew_vars_before_11_2) ? local.homebrew_vars_before_11_2 : "/opt/homebrew/share/qemu/edk2-aarch64-vars.fd"
  efi_firmware_vars         = var.efi_firmware_vars != "" ? var.efi_firmware_vars : local.homebrew_vars

  // Rendered in memory and attached as a throwaway ISO. Never written to the repo.
  autounattend = templatefile(abspath("${path.root}/answer/autounattend.xml.pkrtpl"), {
    image_name     = var.windows_image_name
    product_key    = local.product_key
    locale         = var.windows_locale
    timezone       = var.windows_timezone
    admin_password = replace(replace(replace(var.build_password, "&", "&amp;"), "<", "&lt;"), ">", "&gt;")
  })
}

source "qemu" "windows_arm64" {
  qemu_binary  = "qemu-system-aarch64"
  machine_type = "virt,gic-version=3,highmem=on"
  accelerator  = "hvf"
  cpus         = var.vm_cpus
  memory       = var.vm_memory_mb
  headless     = var.headless
  vnc_port_min = var.vnc_port == 0 ? 5900 : var.vnc_port
  vnc_port_max = var.vnc_port == 0 ? 6000 : var.vnc_port

  efi_boot          = true
  efi_firmware_code = var.efi_firmware_code
  efi_firmware_vars = local.efi_firmware_vars

  disk_size      = var.vm_disk_size
  format         = "qcow2"
  disk_interface = "virtio"
  net_device     = "virtio-net-pci"

  iso_url      = var.windows_iso_path
  iso_checksum = var.windows_iso_checksum

  // Never put a "-drive" entry in qemuargs. Packer treats any qemuargs key as a
  // full replacement of its defaults for that key, so a single "-drive" removes
  // the system disk, the Windows ISO, the answer ISO and the UEFI pflash units
  // and the VM then sits at a blank firmware screen until WinRM times out.
  // The virt machine defaults block devices to virtio, which WinPE cannot read
  // before the drivers load, so the ISOs are declared with if=none
  // (cdrom_interface = "none") and attached below as USB CD-ROMs, which WinPE
  // supports natively. The virtio-win ISO uses -blockdev for the same reason
  // it cannot use -drive.
  cdrom_interface = "none"
  qemuargs = [
    ["-cpu", "host"],
    ["-device", "ramfb"],
    ["-device", "qemu-xhci,id=xhci"],
    ["-device", "usb-kbd"],
    ["-device", "usb-tablet"],
    // The startup disk is attached first and explicitly on the xhci controller
    // above, the one that already carries the Windows ISO. Firmware enumerates
    // xhci ports in order, so the disk the shell fallback needs is found before
    // the slow CD-ROMs, and it is the only USB disk so it stays disk 0 in
    // WinPE (the answer file installs to DiskID 1). Do not move it to virtio:
    // that changes the WinPE disk order and breaks DiskID 1.
    ["-blockdev", "driver=vvfat,node-name=bk-startup,dir=${abspath("${path.root}/startup")},fat-type=16,label=BKSTARTUP,read-only=on"],
    ["-device", "usb-storage,bus=xhci.0,drive=bk-startup"],
    // cdrom0 is the Windows ISO, cdrom1 the answer ISO (Packer's order).
    //
    // NEVER give a device a bootindex here, and never add a "-boot" option.
    // QEMU then passes a boot order to the firmware (the fw_cfg file
    // "bootorder") and edk2 (SetBootOrderFromQemu in QemuBootOrderLib) rewrites
    // BootOrder from it on EVERY boot: entries QEMU did not list that start
    // with PciRoot() or HD() are dropped and their Boot#### variables deleted.
    // That is exactly the "Windows Boot Manager" entry Setup creates on the
    // system disk, so the restart after Setup's file copy fell into the UEFI
    // shell. Without a bootindex QEMU sends no boot order, edk2 keeps BootOrder
    // as it is. Firmware makes no entry for the Windows ISO (only one for the
    // BKSTARTUP disk, which fails fast with Not Found), so the first boot lands
    // in the UEFI shell and startup.nsh starts Setup from the ISO's boot image,
    // where "Press any key to boot from CD or DVD" appears.
    ["-device", "usb-storage,drive=cdrom0"],
    ["-device", "usb-storage,drive=cdrom1"],
    ["-blockdev", "driver=file,node-name=virtio-win-file,filename=${var.virtio_iso_path},read-only=on"],
    ["-blockdev", "driver=raw,node-name=virtio-win,file=virtio-win-file,read-only=on"],
    ["-device", "usb-bot,id=virtio-win-bot"],
    ["-device", "scsi-cd,bus=virtio-win-bot.0,drive=virtio-win"],
    // The UEFI shell fallback disk is attached above. The shell reads FAT but
    // not the ISO9660 answer ISO, so startup.nsh sits on a tiny read-only FAT
    // disk that QEMU builds on the fly from the startup directory (vvfat). The
    // script is also copied to EFI/BOOT/startup.nsh. The script scans every
    // mapping and assumes no FS number.
    // Everything firmware and startup.nsh print goes to a log file next to the
    // disk, so a build that ends in the UEFI shell leaves its evidence behind.
    ["-serial", "file:${abspath(var.output_directory)}/uefi-serial.log"],
  ]

  cd_label = "BKANSWER"
  cd_content = {
    "Autounattend.xml" = local.autounattend
  }
  cd_files = [
    "${path.root}/answer/bootstrap.ps1",
  ]

  // UEFI shows "Press any key to boot from CD or DVD" for about five seconds
  // after the firmware starts the Windows ISO, and the timing varies with host
  // load. A missed prompt sends firmware to the UEFI shell. So press the up
  // arrow every half second for 30 seconds: one press lands in the prompt.
  // Any key satisfies it, and the key must not be able to act on a Setup
  // dialog. The spacebar and Enter press the focused button, and Setup's
  // Cancel button is focused, so a stray press opens "Are you sure you want to
  // quit?" and the next one can answer Yes. Esc is Cancel too. The up arrow only
  // moves focus. The count stays bounded so the presses end long before Setup
  // is installing. Setup restarts the VM several times. Setup writes a
  // "Windows Boot Manager" entry to the variable store pflash and puts it first
  // in BootOrder, and with no bootindex above, firmware keeps it, so every
  // restart boots the installed Windows with no typing. The very first boot
  // always lands in the UEFI shell, where startup.nsh on the BKSTARTUP disk
  // starts Setup from the ISO (any of these key presses also ends the shell's
  // five second countdown). The \EFI\BOOT\BOOTAA64.EFI loader that the answer
  // file copies and the installed-Windows branch of startup.nsh are a safety
  // net for a later restart that still lands in the shell.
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
  shutdown_timeout = "15m"

  vm_name          = "windows-arm64.qcow2"
  output_directory = var.output_directory
}

build {
  name    = "windows-arm64"
  sources = ["source.qemu.windows_arm64"]

  provisioner "file" {
    source      = var.agent_binary
    destination = "C:/Windows/Temp/backroom-agent.exe"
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
      "& 'C:/Windows/Temp/backroom/Install-Agent.ps1' -AgentPath 'C:/Windows/Temp/backroom-agent.exe'",
    ]
  }

  provisioner "windows-restart" {
    restart_timeout = "30m"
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
