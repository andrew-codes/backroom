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
  headless     = true

  efi_boot          = true
  efi_firmware_code = var.efi_firmware_code
  efi_firmware_vars = var.efi_firmware_vars

  disk_size      = var.vm_disk_size
  format         = "qcow2"
  disk_interface = "virtio"
  net_device     = "virtio-net-pci"

  iso_url      = var.windows_iso_path
  iso_checksum = var.windows_iso_checksum

  // The virtio-win ISO and the answer file ISO are attached as extra CD-ROMs.
  qemuargs = [
    ["-cpu", "host"],
    ["-device", "ramfb"],
    ["-device", "qemu-xhci"],
    ["-device", "usb-kbd"],
    ["-device", "usb-tablet"],
    ["-drive", "file=${var.virtio_iso_path},media=cdrom,if=none,id=virtio-win,readonly=on"],
    ["-device", "usb-storage,drive=virtio-win"],
  ]

  cd_label = "BKANSWER"
  cd_content = {
    "autounattend.xml" = local.autounattend
  }
  cd_files = [
    "${path.root}/answer/bootstrap.ps1",
  ]

  // UEFI asks for a key press to boot the installer ISO.
  boot_wait    = "4s"
  boot_command = ["<spacebar><wait2><spacebar><wait2><spacebar>"]

  communicator   = "winrm"
  winrm_username = "Administrator"
  winrm_password = var.build_password
  winrm_use_ssl  = false
  winrm_insecure = true
  winrm_timeout  = "90m"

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
