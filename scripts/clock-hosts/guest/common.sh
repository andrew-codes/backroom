# Shared by the product scripts and measure.sh, inside the machine.
export BACKROOM_HOME=/root/br
backroom=/opt/clock/backroom

# import_image FORMAT puts the Windows image in the machine's backroom store
# with a disk the product can read.
import_image() {
  chmod +x "$backroom"
  mkdir -p /opt/clock/bundle
  cd /opt/clock/bundle || return
  qemu_img=$(command -v qemu-img)
  "$qemu_img" convert -O "$1" /mnt/image/windows.qcow2 "windows.$1"
  printf '{"schema":1,"arch":"amd64","os":"windows","disk":"windows.%s","disk_format":"%s"}\n' "$1" "$1" >manifest.json
  tar -cf ../bundle.tar manifest.json "windows.$1"
  rm "windows.$1"
  "$backroom" image import ../bundle.tar win11:1
  rm ../bundle.tar
}
