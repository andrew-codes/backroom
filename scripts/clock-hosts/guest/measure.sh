#!/usr/bin/env bash
# Boots the Windows guest once per host time zone and prints its clock against
# the host's. The guest has no network, so nothing corrects its clock.
set -euo pipefail
product=$1
# shellcheck source=common.sh
. /opt/clock/common.sh
export BACKROOM_BOOT_TIMEOUT=30m
[ "$product" != vmware ] || export BACKROOM_VMRUN=/opt/clock/vmrun

if [ "$product" = proxmox ]; then
  export BACKROOM_PROXMOX_URL=https://clockhost.lan:8006
  export BACKROOM_PROXMOX_TOKEN_ID='root@pam!clock'
  export BACKROOM_PROXMOX_TOKEN_SECRET_FILE=/root/pve-token
  export BACKROOM_PROXMOX_NODE=clockhost BACKROOM_PROXMOX_STORAGE=local
  BACKROOM_PROXMOX_FINGERPRINT=$(openssl x509 -in /etc/pve/local/pve-ssl.pem -noout -fingerprint -sha256 | cut -d= -f2)
  export BACKROOM_PROXMOX_FINGERPRINT
  [ -s /root/pve-token ] || (umask 077 && pveum user token add root@pam clock --privsep 0 --output-format json | sed -n 's/.*"value" *: *"\([^"]*\)".*/\1/p' >/root/pve-token)
fi

cat >/root/backroom.yaml <<YAML
version: 1
name: clock
backend: $product
image:
  name: win11
  tag: "1"
resources:
  cpus: 4
  memory: 3GiB
network:
  mode: none
YAML
br() { "$backroom" -c /root/backroom.yaml "$@"; }
# cmd and not PowerShell: this many VMs deep, PowerShell takes minutes to start
# and a guest has frozen before it answered.
guest() { br exec clock -- cmd /c "$1" | tr -d '\r'; }

"$backroom" version
trap 'br down clock >/dev/null 2>&1 || true' EXIT
for zone in ${ZONES:?}; do
  timedatectl set-timezone "$zone"
  # The products' services read the time zone when they start.
  case $product in
    virtualbox) pkill VBoxSVC || true; sleep 3 ;;
    proxmox) systemctl restart pvestatd pvedaemon pveproxy qmeventd; sleep 10 ;;
  esac
  echo "-- host zone $zone ($(date +%z))"
  br doctor --config /root/backroom.yaml || true
  start=$(date +%s)
  br up
  echo "up took $(($(date +%s) - start)) s"
  for i in 1 2 3 4 5; do
    before=$(date +%s.%N)
    shown=$(guest 'echo %date% %time%')
    after=$(date +%s.%N)
    # The image's time zone is UTC, so the local time cmd shows is UTC.
    g=$(date -u -d "$(grep -oE '[0-9]+/[0-9]+/[0-9]+ +[0-9:.]+' <<<"$shown")" +%s.%N)
    awk -v g="$g" -v b="$before" -v a="$after" -v i="$i" \
      'BEGIN { printf "reading %d: guest minus host is between %.2f and %.2f s\n", i, g - a, g - b }'
  done
  echo "guest zone $(guest 'tzutil /g')"
  case $product in
    virtualbox) VBoxManage showvminfo backroom-clock --machinereadable | grep -iE '^(rtc|nic1=|firmware=)' || true ;;
    proxmox) qm list; qm config "$(qm list | awk '$2 == "clock" {print $1}')" | grep -E '^(localtime|ostype|net0):' || echo "no localtime or net0 line in the VM config" ;;
    vmware) grep -ihE '^(rtc|ethernet0)' "$BACKROOM_HOME"/vmware/clock/*.vmx || echo "no rtc or ethernet0 line in the vmx" ;;
  esac
  br down clock
done
