//go:build linux || darwin

package backend

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/config"
)

// vmdkInfo is what qemu-img 11.1.2 answers to `info --output=json` for a 24 GiB
// monolithicSparse vmdk. The first virtual-size in it is the file's own length.
const vmdkInfo = `{
    "children": [
        {
            "name": "file",
            "info": {
                "children": [
                ],
                "virtual-size": 3211264,
                "filename": "disk.vmdk",
                "format": "file",
                "actual-size": 20480,
                "format-specific": {
                    "type": "file",
                    "data": {
                    }
                },
                "dirty-flag": false
            }
        }
    ],
    "virtual-size": 25769803776,
    "filename": "disk.vmdk",
    "cluster-size": 65536,
    "format": "vmdk",
    "actual-size": 20480,
    "format-specific": {
        "type": "vmdk",
        "data": {
            "cid": 2251286697,
            "parent-cid": 4294967295,
            "create-type": "monolithicSparse",
            "extents": [
                {
                    "virtual-size": 25769803776,
                    "filename": "disk.vmdk",
                    "cluster-size": 65536,
                    "format": ""
                }
            ]
        }
    },
    "dirty-flag": false
}`

// The disk of a new VM is at least as big as its image's, and as big as the
// definition asks for. Without that a Windows image does not boot, as
// agent-docs/decisions/0063-qemu-never-cuts-the-image-disk.md records. The
// definitions go through config.Parse, because an omitted size and a written
// 20GiB differ only there.
func TestQEMUCreateNeverCutsTheImageDisk(t *testing.T) {
	const (
		qcow2Disk = `{"schema":1,"arch":"amd64","disk":"disk.qcow2","disk_format":"qcow2"}`
		vmdkDisk  = `{"schema":1,"arch":"amd64","disk":"disk.vmdk","disk_format":"vmdk"}`
		noDisk    = `{"schema":1,"arch":"amd64","kernel":"vmlinuz"}`
	)
	for name, tc := range map[string]struct {
		manifest  string
		imageDisk uint64
		disk      string // the definition's resources.disk; empty omits it
		want      uint64 // the size of the VM's disk, or 0 for a refusal
		refusal   []string
	}{
		"omitted, bigger image":         {qcow2Disk, 24 << 30, "", 24 << 30, nil},
		"omitted, smaller image":        {qcow2Disk, 4 << 30, "", 20 << 30, nil},
		"omitted, no image disk":        {noDisk, 0, "", 20 << 30, nil},
		"omitted, format of qemu-img":   {vmdkDisk, 0, "", 24 << 30, nil},
		"the image's size":              {qcow2Disk, 24 << 30, "24GiB", 24 << 30, nil},
		"bigger than the image":         {qcow2Disk, 24 << 30, "30GiB", 30 << 30, nil},
		"the default, written out":      {qcow2Disk, 24 << 30, "20GiB", 0, []string{"resources.disk 20GiB", "image's disk (24GiB)", "24GiB or more"}},
		"one MiB too small":             {qcow2Disk, 24 << 30, "24575MiB", 0, []string{"24575MiB", "24GiB or more"}},
		"too small, not in whole MiB":   {qcow2Disk, 24<<30 + 512, "24GiB", 0, []string{"25769804288 bytes", "24577MiB or more"}},
		"too small, format of qemu-img": {vmdkDisk, 0, "20GiB", 0, []string{"image's disk (24GiB)"}},
	} {
		t.Run(name, func(t *testing.T) {
			b := newTestBackend(t)
			calls := filepath.Join(t.TempDir(), "calls")
			fakeBin(t, "qemu-img", `if [ "$1" = info ]; then cat <<'JSON'
`+vmdkInfo+`
JSON
exit 0; fi
echo "$@" >> "`+calls+`"`)
			yaml := "version: 1\nname: vm1\nimage: {name: base, tag: latest}\n"
			if tc.disk != "" {
				yaml += "resources: {disk: " + tc.disk + "}\n"
			}
			c, err := config.Parse([]byte(yaml))
			if err != nil {
				t.Fatal(err)
			}
			img := bundle(t, tc.manifest, map[string]string{"disk.qcow2": qcow2Header(tc.imageDisk), "disk.vmdk": "KDMV", "vmlinuz": "k"})

			_, err = b.Create(t.Context(), CreateSpec{Config: *c, ImagePath: img})

			made, _ := os.ReadFile(calls)
			if tc.want == 0 {
				for _, part := range tc.refusal {
					if err == nil || !strings.Contains(err.Error(), part) {
						t.Errorf("err = %v, want it to say %q", err, part)
					}
				}
				if _, serr := os.Stat(b.vmDir("vm1")); len(made) != 0 || !os.IsNotExist(serr) {
					t.Errorf("a refused create made a disk (%q) or left the VM's directory (%v)", made, serr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			args := strings.Fields(string(made))
			if want := strconv.FormatUint(tc.want, 10); len(args) == 0 || args[len(args)-1] != want {
				t.Errorf("qemu-img %q, want a disk of %s bytes", args, want)
			}
			if backed := slices.Contains(args, "-b"); backed != (tc.manifest != noDisk) {
				t.Errorf("qemu-img %q: backed by the image = %t", args, backed)
			}
		})
	}
}

// A qemu-img that cannot read the image stops the create: with the size unknown
// the disk could be cut.
func TestQEMUCreateStopsWhenTheImageDiskHasNoSize(t *testing.T) {
	c, err := config.Parse([]byte("version: 1\nname: vm1\nimage: {name: base, tag: latest}\n"))
	if err != nil {
		t.Fatal(err)
	}
	vmdk := bundle(t, `{"schema":1,"arch":"amd64","disk":"disk.vmdk","disk_format":"vmdk"}`, map[string]string{"disk.vmdk": "x"})
	qcow := bundle(t, `{"schema":1,"arch":"amd64","disk":"disk.qcow2","disk_format":"qcow2"}`, map[string]string{"disk.qcow2": strings.Repeat("x", 64)})
	for name, tc := range map[string]struct{ img, qemuImg, want string }{
		"not the format it names": {vmdk, `echo "Could not open 'disk.vmdk': invalid VMDK image descriptor" >&2; exit 1`, "invalid VMDK image descriptor"},
		"an answer with no size":  {vmdk, `echo '{"format": "vmdk"}'`, "no virtual size"},
		"not a qcow2":             {qcow, `exit 0`, "not a qcow2 image"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newTestBackend(t)
			fakeBin(t, "qemu-img", tc.qemuImg)
			_, err := b.Create(t.Context(), CreateSpec{Config: *c, ImagePath: tc.img})
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "size of the image's disk") {
				t.Errorf("err = %v, want one about the size that says %q", err, tc.want)
			}
		})
	}
}
