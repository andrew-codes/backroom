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
  // Rendered in memory and attached as a throwaway ISO. Never written to the repo.
  autounattend = templatefile(abspath("${path.root}/answer/autounattend.xml.pkrtpl"), {
    image_name     = var.windows_image_name
    product_key    = var.windows_product_key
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
  efi_firmware_vars = var.efi_firmware_vars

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
    // cdrom0 is the Windows ISO, cdrom1 the answer ISO (Packer's order).
    ["-device", "usb-storage,drive=cdrom0,bootindex=1"],
    ["-device", "usb-storage,drive=cdrom1"],
    ["-blockdev", "driver=file,node-name=virtio-win-file,filename=${var.virtio_iso_path},read-only=on"],
    ["-blockdev", "driver=raw,node-name=virtio-win,file=virtio-win-file,read-only=on"],
    ["-device", "usb-bot,id=virtio-win-bot"],
    ["-device", "scsi-cd,bus=virtio-win-bot.0,drive=virtio-win"],
  ]

  cd_label = "BKANSWER"
  cd_content = {
    "autounattend.xml" = local.autounattend
  }
  cd_files = [
    "${path.root}/answer/bootstrap.ps1",
  ]

  // UEFI shows "Press any key to boot from CD or DVD" for a few seconds. The
  // key presses are repeated so one lands whatever the firmware start-up time.
  boot_wait    = "3s"
  boot_command = ["<spacebar><wait1><spacebar><wait1><spacebar><wait1><spacebar><wait1><spacebar><wait1><spacebar><wait1><spacebar><wait1><spacebar><wait1><spacebar><wait1><spacebar>"]

  communicator   = "winrm"
  winrm_username = "Administrator"
  winrm_password = var.build_password
  winrm_use_ssl  = false
  winrm_insecure = true
  winrm_timeout  = var.winrm_timeout

  shutdown_command = "shutdown /s /t 10 /f /d p:4:1 /c \"Packer shutdown\""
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

  // Removes build leftovers, closes WinRM and disables the build account.
  provisioner "powershell" {
    inline = [
      "& 'C:/backroom/Complete-Image.ps1'",
    ]
  }
}
