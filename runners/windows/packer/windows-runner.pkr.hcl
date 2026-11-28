// Windows Server template for backroom Hyper-V backend tests, built on Proxmox.
//
// The template holds: VirtIO drivers and the QEMU guest agent, the Hyper-V role,
// Git, the Go toolchain and the GitHub Actions runner (unregistered). The
// result is a Proxmox template in your own cluster. It is never exported,
// committed or distributed: Windows images are licensed software.

packer {
  required_version = ">= 1.11.0"

  required_plugins {
    proxmox = {
      source  = "github.com/hashicorp/proxmox"
      version = ">= 1.2.2"
    }
  }
}

locals {
  // Rendered in memory and attached as a throwaway ISO. Never written to the repo.
  autounattend = templatefile(abspath("${path.root}/answer/autounattend.xml.pkrtpl"), {
    image_name        = var.windows_image_name
    virtio_driver_dir = var.virtio_driver_dir
    product_key       = var.windows_product_key
    locale            = var.windows_locale
    timezone          = var.windows_timezone
    admin_password    = replace(replace(replace(var.build_password, "&", "&amp;"), "<", "&lt;"), ">", "&gt;")
  })
}

source "proxmox-iso" "windows_runner" {
  proxmox_url              = var.proxmox_url
  username                 = var.proxmox_username
  token                    = var.proxmox_token
  node                     = var.proxmox_node
  insecure_skip_tls_verify = var.proxmox_insecure_tls

  vm_name              = "${var.template_name}-build"
  vm_id                = var.vm_id == 0 ? null : var.vm_id
  template_name        = var.template_name
  template_description = "backroom Windows runner (Hyper-V, Go, Actions runner). Built by Packer. Not for distribution."
  tags                 = "backroom;windows-runner"

  // q35 + OVMF (UEFI), host CPU: the starting point for nested virtualization.
  os       = "win11"
  machine  = "q35"
  bios     = "ovmf"
  cpu_type = var.vm_cpu_type
  cores    = var.vm_cores
  sockets  = 1
  memory   = var.vm_memory_mb

  efi_config {
    efi_storage_pool  = var.vm_storage_pool
    efi_type          = "4m"
    pre_enrolled_keys = true
  }

  scsi_controller = "virtio-scsi-single"
  disks {
    type         = "scsi"
    disk_size    = "${var.vm_disk_gb}G"
    storage_pool = var.vm_storage_pool
    io_thread    = true
    discard      = true
    ssd          = true
  }

  network_adapters {
    model    = "virtio"
    bridge   = var.network_bridge
    vlan_tag = var.network_vlan_tag
    firewall = false
  }

  // Windows installer, then the virtio-win ISO, then the answer file ISO.
  boot_iso {
    type         = "sata"
    iso_file     = var.windows_iso_file
    iso_checksum = var.windows_iso_checksum
    unmount      = true
  }

  additional_iso_files {
    type         = "sata"
    iso_file     = var.virtio_iso_file
    iso_checksum = var.virtio_iso_checksum
    unmount      = true
  }

  additional_iso_files {
    type             = "sata"
    iso_storage_pool = var.iso_storage_pool
    cd_label         = "BKANSWER"
    unmount          = true
    cd_content = {
      "autounattend.xml" = local.autounattend
    }
    cd_files = [
      "${path.root}/answer/bootstrap.ps1",
    ]
  }

  // UEFI firmware asks for a key press to boot the installer ISO.
  boot_wait    = "4s"
  boot_command = ["<spacebar><wait2><spacebar><wait2><spacebar>"]

  qemu_agent = true

  // The answer file installs the guest agent and opens WinRM for the build only.
  communicator   = "winrm"
  winrm_username = "Administrator"
  winrm_password = var.build_password
  winrm_use_ssl  = false
  winrm_insecure = true
  winrm_timeout  = "90m"

  task_timeout = "20m"
}

build {
  name    = "windows-runner"
  sources = ["source.proxmox-iso.windows_runner"]

  provisioner "file" {
    source      = "${path.root}/../scripts/"
    destination = "C:/Windows/Temp/backroom/"
  }

  provisioner "powershell" {
    inline = [
      "New-Item -ItemType Directory -Force -Path C:/backroom | Out-Null",
      "Copy-Item -Path C:/Windows/Temp/backroom/* -Destination C:/backroom -Recurse -Force",
    ]
  }

  provisioner "powershell" {
    inline = [
      "& 'C:/Windows/Temp/backroom/Install-Tools.ps1' -GitVersion '${var.git_version}' -GoVersion '${var.go_version}'",
    ]
  }

  provisioner "powershell" {
    environment_vars = ["BACKROOM_RUNNER_PASSWORD=${var.runner_password}"]
    inline = [
      "& 'C:/Windows/Temp/backroom/Install-Runner.ps1' -RunnerVersion '${var.runner_version}'",
    ]
  }

  provisioner "powershell" {
    inline = [
      "& 'C:/Windows/Temp/backroom/Install-HyperV.ps1' -Enable:${var.enable_hyperv ? "$true" : "$false"}",
    ]
  }

  provisioner "windows-restart" {
    restart_timeout = "30m"
  }

  provisioner "powershell" {
    inline = [
      "& 'C:/Windows/Temp/backroom/Test-ImageContents.ps1' -ExpectHyperV:${var.enable_hyperv ? "$true" : "$false"}",
    ]
  }

  // Registers the first-boot lockdown task and removes build leftovers. The
  // template is then stopped by Packer through the Proxmox API.
  provisioner "powershell" {
    inline = [
      "& 'C:/backroom/Complete-Template.ps1' -KeepAdministrator:${var.keep_administrator ? "$true" : "$false"}",
    ]
  }

}
