// Variables for the backroom Windows runner template.
//
// Nothing secret or site-specific has a default here. ISOs, credentials and
// tokens are supplied at build time through PKR_VAR_* environment variables or
// an untracked *.auto.pkrvars.hcl file (both are git-ignored). See
// docs/runners/windows.md.

// ---- Proxmox connection ----------------------------------------------------

variable "proxmox_url" {
  type        = string
  description = "Proxmox API URL, for example https://pve.example:8006/api2/json."
}

variable "proxmox_username" {
  type        = string
  description = "Proxmox API token ID, for example packer@pve!backroom."
}

variable "proxmox_token" {
  type        = string
  sensitive   = true
  description = "Proxmox API token secret."
}

variable "proxmox_node" {
  type        = string
  description = "Proxmox node that builds the template."
}

variable "proxmox_insecure_tls" {
  type        = bool
  default     = false
  description = "Skip TLS verification of the Proxmox API. Only for a self-signed homelab certificate."
}

// ---- Storage and network ---------------------------------------------------

variable "vm_storage_pool" {
  type        = string
  description = "Storage pool for the system disk and EFI disk, for example local-lvm."
}

variable "iso_storage_pool" {
  type        = string
  description = "Storage that holds ISOs and receives the generated answer-file ISO."
}

variable "network_bridge" {
  type        = string
  description = "Bridge the build VM attaches to. It needs DHCP and outbound internet access."
}

variable "network_vlan_tag" {
  type        = string
  default     = ""
  description = "Optional VLAN tag for the build NIC."
}

// ---- ISOs (never committed, never distributed) -----------------------------

variable "windows_iso_file" {
  type        = string
  description = "Windows Server ISO already on Proxmox storage, for example nas-iso:iso/windows-server-2025.iso."
}

variable "windows_iso_checksum" {
  type        = string
  default     = "none"
  description = "Checksum of the Windows ISO as sha256:<hex>. Use none to skip verification."
}

variable "virtio_iso_file" {
  type        = string
  description = "virtio-win ISO already on Proxmox storage, for example nas-iso:iso/virtio-win.iso."
}

variable "virtio_iso_checksum" {
  type        = string
  default     = "none"
  description = "Checksum of the virtio-win ISO as sha256:<hex>. Use none to skip verification."
}

// ---- Windows installation --------------------------------------------------

variable "windows_image_name" {
  type        = string
  description = "Image name inside install.wim to install, as listed by DISM /Get-WimInfo."
}

variable "virtio_driver_dir" {
  type        = string
  default     = "2k25"
  description = "Folder of the virtio-win ISO that matches the guest OS (2k22, 2k25, ...)."
}

variable "windows_product_key" {
  type        = string
  default     = ""
  sensitive   = true
  description = "Optional Windows product key. Leave empty for an evaluation image."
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

// ---- Credentials (random per build, supplied by the caller) ----------------

variable "build_password" {
  type        = string
  sensitive   = true
  description = "Temporary password of the built-in Administrator during the build. Generate a fresh one per build; the finalize step randomizes and disables the account."
}

variable "runner_password" {
  type        = string
  sensitive   = true
  description = "Password of the non-admin local runner account baked into the template. Use a random value."
}

// ---- Template VM shape -----------------------------------------------------

variable "template_name" {
  type        = string
  default     = "backroom-windows-runner"
  description = "Name of the resulting Proxmox template."
}

variable "vm_id" {
  type        = number
  default     = 0
  description = "Optional fixed VM ID for the template. 0 lets Proxmox choose."
}

variable "vm_cores" {
  type        = number
  default     = 4
  description = "vCPU cores. Nested Hyper-V test VMs need headroom."
}

variable "vm_memory_mb" {
  type        = number
  default     = 16384
  description = "Memory in MiB."
}

variable "vm_disk_gb" {
  type        = number
  default     = 100
  description = "System disk size in GiB."
}

variable "vm_cpu_type" {
  type        = string
  default     = "host"
  description = "Proxmox CPU type. host is the starting point for nested Hyper-V. Try a named EPYC model if the guest freezes."
}

// ---- Tooling baked into the image ------------------------------------------

variable "runner_version" {
  type        = string
  description = "GitHub Actions runner version without the leading v, for example 2.338.2."
}

variable "go_version" {
  type        = string
  description = "Go toolchain version without the go prefix, for example 1.25.4."
}

variable "git_version" {
  type        = string
  description = "Git for Windows version tag without the leading v, for example 2.52.0.windows.1."
}

variable "enable_hyperv" {
  type        = bool
  default     = true
  description = "Install the Hyper-V role. Turn off to build a template on a host that does not expose virtualization extensions yet."
}

variable "keep_administrator" {
  type        = bool
  default     = false
  description = "Keep the built-in Administrator account enabled in the template. Only for the single long-lived probe VM; clone-per-job images leave it disabled."
}
