// Variables for the Windows 11 ARM64 image. Nothing secret or site specific has
// a default. Supply values with PKR_VAR_* environment variables or an untracked
// *.auto.pkrvars.hcl file (both are git-ignored). See docs/images/windows-arm64.md.

variable "windows_iso_path" {
  type        = string
  description = "Path to the Windows 11 ARM64 ISO you are licensed to use."
}

variable "windows_iso_checksum" {
  type        = string
  description = "Checksum of the Windows ISO as sha256:<hex>."
}

variable "virtio_iso_path" {
  type        = string
  description = "Path to the virtio-win ISO (it carries the ARM64 drivers)."
}

variable "agent_binary" {
  type        = string
  description = "Path to backroom-agent.exe built for windows/arm64 (make agent-windows-arm64)."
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
  description = "Windows product key. Leave empty to use the generic install key for windows_image_name (Windows 11 Home, Home N, Pro, Pro N, Enterprise, Education); it installs but never activates. Required for any other windows_image_name, otherwise packer validate fails."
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

variable "efi_firmware_code" {
  type        = string
  default     = "/opt/homebrew/share/qemu/edk2-aarch64-code.fd"
  description = "QEMU edk2 aarch64 UEFI code image."
}

variable "efi_firmware_vars" {
  type        = string
  default     = ""
  description = "QEMU edk2 ARM UEFI variable store template. Leave empty to use the one Homebrew's QEMU ships."
}

variable "vm_cpus" {
  type    = number
  default = 4
}

variable "vm_memory_mb" {
  type    = number
  default = 8192
}

variable "vm_disk_size" {
  type        = string
  default     = "64G"
  description = "Disk size. The image is a sparse qcow2, so this is a ceiling."
}

variable "output_directory" {
  type        = string
  default     = "output/windows-arm64"
  description = "Where Packer writes the built disk."
}

variable "winrm_timeout" {
  type        = string
  default     = "90m"
  description = "How long Packer waits for WinRM. Use a short value such as 25m with build.sh --debug."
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
