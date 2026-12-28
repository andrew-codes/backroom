package remote

import (
	"archive/tar"
	"bytes"
	"fmt"
	"io"
	"mime/multipart"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// PVE 8.3 (pve-storage Storage.pm: UPLOAD_IMPORT_EXT_RE_1) accepts exactly one
// file type for an import upload, `.ova`, both on the upload API and on
// download-url. A disk reaches an import storage only inside an OVA, a tar
// archive holding an `.ovf` descriptor (Status.pm assert_ova_contents lists
// the archive and wants a name ending in .ovf) and the disk. A guest then
// imports from `<storage>:import/<file>.ova/<disk>` (OVA_CONTENT_RE_1 allows a
// disk named *.qcow2, *.raw or *.vmdk); PVE extracts that member into the
// import working storage and imports it from there.
const ovaExt = ".ova"

// ovaDiskRE is the part of PVE's SAFE_CHAR_WITH_WHITESPACE_CLASS_RE plus
// OVA_CONTENT_RE_1 that the inner disk name must match.
var ovaDiskRE = regexp.MustCompile(`^[ a-zA-Z0-9.+=_-]+\.(qcow2|raw|vmdk)$`)

// ovfDescriptor is the OVF an upload carries. PVE only requires the member to
// exist; it is not read when a guest imports a single disk by name. It is
// still a well-formed OVF 1.0 envelope so a human opening the archive, or a
// later PVE that reads it, finds a valid single-disk appliance.
func ovfDescriptor(disk string, size int64) []byte {
	return fmt.Appendf(nil, `<?xml version="1.0" encoding="UTF-8"?>
<Envelope xmlns="http://schemas.dmtf.org/ovf/envelope/1" xmlns:ovf="http://schemas.dmtf.org/ovf/envelope/1" xmlns:rasd="http://schemas.dmtf.org/wbem/wscim/1/cim-schema/2/CIM_ResourceAllocationSettingData" xmlns:vssd="http://schemas.dmtf.org/wbem/wscim/1/cim-schema/2/CIM_VirtualSystemSettingData">
  <References>
    <File ovf:id="file1" ovf:href="%[1]s" ovf:size="%[2]d"/>
  </References>
  <DiskSection>
    <Info>Virtual disk information</Info>
    <Disk ovf:diskId="vmdisk1" ovf:fileRef="file1" ovf:capacity="%[2]d" ovf:capacityAllocationUnits="byte"/>
  </DiskSection>
  <VirtualSystem ovf:id="backroom">
    <Info>A backroom guest disk</Info>
    <Name>backroom</Name>
    <VirtualHardwareSection>
      <Info>Virtual hardware</Info>
      <System>
        <vssd:ElementName>Virtual Hardware Family</vssd:ElementName>
        <vssd:InstanceID>0</vssd:InstanceID>
        <vssd:VirtualSystemType>vmx-13</vssd:VirtualSystemType>
      </System>
      <Item>
        <rasd:ElementName>Hard Disk 1</rasd:ElementName>
        <rasd:HostResource>ovf:/disk/vmdisk1</rasd:HostResource>
        <rasd:InstanceID>1</rasd:InstanceID>
        <rasd:ResourceType>17</rasd:ResourceType>
      </Item>
    </VirtualHardwareSection>
  </VirtualSystem>
</Envelope>
`, disk, size)
}

// ova describes the archive that carries one disk: the .ova name the import
// storage lists, the disk's name inside it, and the descriptor.
type ova struct {
	file string // backroom-<sha16>.ova
	disk string // backroom-<sha16>.<qcow2|raw>
	ovf  []byte
	path string // the disk on this machine
	size int64
}

func newOVA(path, fileBase, format string) (*ova, error) {
	st, err := os.Stat(filepath.Clean(path))
	if err != nil {
		return nil, err
	}
	o := &ova{
		file: fileBase + ovaExt,
		disk: fileBase + "." + format,
		path: path,
		size: st.Size(),
	}
	if !ovaDiskRE.MatchString(o.disk) {
		return nil, fmt.Errorf("proxmox: disk name %q is not one PVE accepts inside an OVA", o.disk)
	}
	o.ovf = ovfDescriptor(o.disk, o.size)
	return o, nil
}

// volume is the volume id of the archive in storage, and diskVolume the id
// a guest imports from.
func (o *ova) volume(storage string) string     { return storage + ":import/" + o.file }
func (o *ova) diskVolume(storage string) string { return o.volume(storage) + "/" + o.disk }

func padTo512(n int64) int64 { return (n + 511) &^ 511 }

// ovaTarFormat has to hold a disk of 8 GiB or more in one 512-byte header:
// USTAR cannot hold that size, and PAX adds records that tarSize would have to
// count. PVE reads the archive with GNU tar.
const ovaTarFormat = tar.FormatGNU

// tarSize is the exact byte length of the archive write produces: a 512-byte
// header and padded body per member and the 1024-byte end marker.
func (o *ova) tarSize() int64 {
	return 512 + padTo512(int64(len(o.ovf))) + 512 + padTo512(o.size) + 1024
}

// write streams the archive: the descriptor first, then the disk.
func (o *ova) write(w io.Writer) error {
	tw := tar.NewWriter(w)
	if err := tw.WriteHeader(&tar.Header{
		Name: strings.TrimSuffix(o.disk, filepath.Ext(o.disk)) + ".ovf", Mode: 0o644, Size: int64(len(o.ovf)), Format: ovaTarFormat,
	}); err != nil {
		return err
	}
	if _, err := tw.Write(o.ovf); err != nil {
		return err
	}
	f, err := os.Open(filepath.Clean(o.path))
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if err := tw.WriteHeader(&tar.Header{Name: o.disk, Mode: 0o644, Size: o.size, Format: ovaTarFormat}); err != nil {
		return err
	}
	if _, err := io.Copy(tw, f); err != nil {
		return err
	}
	return tw.Close()
}

// uploadBody is the multipart form PVE's upload API takes (content=import and
// the file), as a streaming reader with its exact length known up front, so
// the request has a Content-Length and no chunked encoding.
func (o *ova) uploadBody() (body io.ReadCloser, contentType string, length int64, err error) {
	var head, tail bytes.Buffer
	mw := multipart.NewWriter(&head)
	if err = mw.WriteField("content", "import"); err != nil {
		return nil, "", 0, err
	}
	if _, err = mw.CreateFormFile("filename", o.file); err != nil {
		return nil, "", 0, err
	}
	mw2 := multipart.NewWriter(&tail)
	if err = mw2.SetBoundary(mw.Boundary()); err != nil {
		return nil, "", 0, err
	}
	if err = mw2.Close(); err != nil {
		return nil, "", 0, err
	}
	// tail is "--boundary--\r\n"; the part body ends with a CRLF before it.
	suffix := append([]byte("\r\n"), tail.Bytes()...)
	pr, pw := io.Pipe()
	go func() {
		err := o.write(pw)
		if err != nil {
			// net/http compares a body's read error with ==, which panics on
			// an uncomparable one such as archive/tar's header error.
			err = fmt.Errorf("pack %s: %w", o.file, err)
		}
		_ = pw.CloseWithError(err)
	}()
	rd := io.MultiReader(bytes.NewReader(head.Bytes()), pr, bytes.NewReader(suffix))
	return struct {
		io.Reader
		io.Closer
	}{rd, pr}, mw.FormDataContentType(), int64(head.Len()) + o.tarSize() + int64(len(suffix)), nil
}
