package images

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// build.sh --check names the UEFI files that the build will boot with.
func TestWindowsAMD64BuildFindsTheFirmwareOfEachQEMU(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("build.sh runs on a Mac or Linux host; a Windows PC uses Build-HyperVImage.ps1")
	}
	repoTemplate, err := filepath.Abs(filepath.Join("..", "internal", "qemu", "firmware", "edk2-x86_64-vars.fd"))
	if err != nil {
		t.Fatal(err)
	}
	const distroCode, distroVars = "/usr/share/OVMF/OVMF_CODE_4M.fd", "/usr/share/OVMF/OVMF_VARS_4M.fd"

	for version, tc := range map[string]struct {
		files []string
		vars  string // empty: the template in this repository
	}{
		"before 11.2":           {[]string{"edk2-x86_64-code.fd", "edk2-i386-vars.fd"}, "edk2-i386-vars.fd"},
		"11.2":                  {[]string{"edk2-x86_64-code.fd"}, ""},
		"with the fix for 11.2": {[]string{"edk2-x86_64-code.fd", "edk2-x86_64-vars.fd"}, "edk2-x86_64-vars.fd"},
	} {
		t.Run(version, func(t *testing.T) {
			prefix := t.TempDir()
			bin, share := filepath.Join(prefix, "bin"), filepath.Join(prefix, "share", "qemu")
			for _, d := range []string{bin, share} {
				if err := os.MkdirAll(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			for _, tool := range []string{"qemu-system-x86_64", "qemu-img", "packer", "xorriso"} {
				if err := os.WriteFile(filepath.Join(bin, tool), []byte("#!/bin/sh\n"), 0o700); err != nil { //nolint:gosec // test stand-in
					t.Fatal(err)
				}
			}
			for _, f := range tc.files {
				if err := os.WriteFile(filepath.Join(share, f), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			input := filepath.Join(prefix, "input")
			if err := os.WriteFile(input, nil, 0o600); err != nil {
				t.Fatal(err)
			}

			wantCode, wantVars := filepath.Join(share, "edk2-x86_64-code.fd"), filepath.Join(share, tc.vars)
			if tc.vars == "" {
				wantVars = repoTemplate
				if _, err := os.Stat(distroVars); !errors.Is(err, fs.ErrNotExist) {
					wantCode, wantVars = distroCode, distroVars
				}
			}
			out := output(t, []string{
				"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"),
				"PKR_VAR_efi_firmware_code=", "PKR_VAR_efi_firmware_vars=",
				"PKR_VAR_windows_iso_path=" + input, "PKR_VAR_windows_iso_checksum=none", "PKR_VAR_agent_binary=" + input,
				"PKR_VAR_windows_image_name=Windows 11 Pro", "PKR_VAR_build_password=x",
			}, filepath.Join("windows-amd64", "build.sh"), "--check")
			got := map[string]string{}
			for _, line := range strings.Split(out, "\n") {
				if name, path, ok := strings.Cut(line, ": "); ok {
					got[name] = filepath.Clean(path)
				}
			}
			if got["UEFI code"] != wantCode || got["UEFI variable store template"] != wantVars {
				t.Errorf("build.sh --check chose\n%s\nwant code %s\nand template %s", out, wantCode, wantVars)
			}
		})
	}
}
