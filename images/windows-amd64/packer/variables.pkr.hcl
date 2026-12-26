// Variables for the Windows 11 amd64 image. Nothing secret or site specific has
// a default. Supply values with PKR_VAR_* environment variables or an untracked
// *.auto.pkrvars.hcl file (both are git-ignored). See docs/images/windows-amd64.md.

variable "windows_iso_path" {
  type        = string
  description = "Path to the Windows 11 amd64 ISO you are licensed to use."
}

variable "windows_iso_checksum" {
  type        = string
  description = "Checksum of the Windows ISO as sha256:<hex>."
}

variable "virtio_iso_path" {
  type        = string
  default     = ""
  description = "Optional path to the virtio-win ISO. The build itself needs no virtio driver (it installs on a SATA disk with an e1000e network card, both inbox). When set, the ISO is attached and its drivers are added to the driver store, so the image can later boot from virtio-scsi and virtio-net on Proxmox or libvirt."
}

variable "agent_binary" {
  type        = string
  description = "Path to backroom-agent-amd64.exe (make agent-windows-amd64)."
}

variable "windows_image_name" {
  type        = string
  description = "Image name inside install.wim to install, for example Windows 11 Pro."
}

variable "build_password" {
  type        = string
  sensitive   = true
  description = "Temporary password of the built-in Administrator during the build. Use a fresh random value; the final step randomizes and disables the account."
}

variable "windows_product_key" {
  type        = string
  default     = ""
  sensitive   = true
  description = "Windows product key. Leave empty to use the generic install key for windows_image_name (Windows 11 Home, Home N, Pro, Pro N, Enterprise, Education); it installs but never activates. An evaluation edition needs none. Required for any other windows_image_name, otherwise packer validate fails."
}

variable "windows_locale" {
  type        = string
  default     = "en-US"
  description = "Language, input and system locale for the installed OS."
}

variable "windows_timezone" {
  type        = string
  default     = "UTC"
  description = "Windows time zone name."
}

variable "qemu_binary" {
  type    = string
  default = "qemu-system-x86_64"
}

variable "accelerator" {
  type        = string
  default     = "tcg"
  description = "QEMU accelerator: kvm (Linux with /dev/kvm), hvf (an Intel Mac) or tcg (software emulation, the only choice on Apple silicon; a build takes hours). build.sh picks one when this is unset."
}

variable "vm_cpu" {
  type        = string
  default     = "Skylake-Client-noTSX-IBRS"
  description = "QEMU -cpu model. Windows 11 needs x86-64-v2 (POPCNT, SSE4.2), which the default qemu64 model lacks. build.sh uses host with kvm and hvf."
}

variable "efi_firmware_code" {
  type        = string
  default     = "/opt/homebrew/share/qemu/edk2-x86_64-code.fd"
  description = "QEMU edk2 x86_64 UEFI code image (OVMF)."
}

variable "efi_firmware_vars" {
  type        = string
  default     = ""
  description = "UEFI variable store template that belongs to efi_firmware_code. Leave empty for QEMU's own code image; set it with a code image from elsewhere."
}

variable "vm_cpus" {
  type    = number
  default = 2
}

variable "vm_memory_mb" {
  type    = number
  default = 6144
}

variable "vm_disk_size" {
  type        = string
  default     = "64G"
  description = "Disk size. The image is a sparse qcow2, so this is a ceiling. A guest cannot be given a larger disk than the image on Hyper-V."
}

variable "output_directory" {
  type        = string
  default     = "output/windows-amd64"
  description = "Where Packer writes the built disk."
}

variable "winrm_timeout" {
  type        = string
  default     = "8h"
  description = "How long Packer waits for WinRM. Software emulation installs Windows in hours; use a short value such as 25m with build.sh --debug."
}

variable "headless" {
  type        = bool
  default     = true
  description = "Run QEMU without a window. Packer always exposes the screen over VNC."
}

variable "vnc_port" {
  type        = number
  default     = 0
  description = "Fixed VNC port for the VM screen. 0 lets Packer pick a free port in 5900-6000."
}
