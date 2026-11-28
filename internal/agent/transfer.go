package agent

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Files and directories travel as a tar stream whose single top-level entry is
// named after the source's base name, like `tar -C <parent> -c <base>`. The
// receiver decides where it lands with the rules of cp: into dst when dst is an
// existing directory, else as dst itself.

// packTar writes src, a file or a directory tree, to w as a tar stream. It
// stores regular files, directories and symlinks; anything else (devices,
// sockets, pipes) is an error, since it cannot be copied meaningfully.
func packTar(w io.Writer, src string) error {
	src = filepath.Clean(src)
	top := filepath.Base(src)
	tw := tar.NewWriter(w)
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		name := top
		if rel != "." {
			name = top + "/" + filepath.ToSlash(rel)
		}
		link := ""
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			if link, err = os.Readlink(p); err != nil {
				return err
			}
		case info.IsDir(), info.Mode().IsRegular():
		default:
			return fmt.Errorf("%s: not a regular file, directory or symlink", p)
		}
		hdr, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		hdr.Name = name
		if info.IsDir() {
			hdr.Name += "/"
		}
		hdr.Uid, hdr.Gid, hdr.Uname, hdr.Gname = 0, 0, "", ""
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		f, err := os.Open(p) //nolint:gosec // copying the file the user named
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		_, err = io.Copy(tw, f)
		return err
	})
	if err != nil {
		return err
	}
	return tw.Close()
}

// extractTar unpacks a stream made by packTar to dst, following the cp rules
// above. The stream is untrusted (a guest may send anything), so names that
// leave the destination, special files, and any path that passes through a
// symlink already on disk are refused.
func extractTar(r io.Reader, dst string) error {
	dst = filepath.Clean(dst)
	tr := tar.NewReader(r)
	var root, top string
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			if root == "" {
				return errors.New("empty archive")
			}
			return nil
		}
		if err != nil {
			return err
		}
		name := path.Clean(hdr.Name)
		if name == "." || path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") {
			return fmt.Errorf("unsafe archive entry %q", hdr.Name)
		}
		first, rest, _ := strings.Cut(name, "/")
		if root == "" {
			top = first
			root = dst
			if fi, err := os.Stat(dst); err == nil && fi.IsDir() {
				root = filepath.Join(dst, top)
			}
		} else if first != top {
			return fmt.Errorf("archive has a second top-level entry %q", first)
		}
		target := root
		if rest != "" {
			target = filepath.Join(root, filepath.FromSlash(rest))
		}
		if err := checkNoSymlinkParents(root, target); err != nil {
			return err
		}
		if err := extractEntry(tr, hdr, target); err != nil {
			return err
		}
	}
}

// checkNoSymlinkParents refuses target when a directory above it, inside root,
// is a symlink: writing through it could land anywhere.
func checkNoSymlinkParents(root, target string) error {
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("unsafe archive path %q", target)
	}
	if rel == "." {
		return nil
	}
	cur := root
	parts := strings.Split(rel, string(filepath.Separator))
	for _, p := range parts[:len(parts)-1] {
		cur = filepath.Join(cur, p)
		fi, err := os.Lstat(cur)
		if err != nil {
			return err
		}
		if fi.Mode()&fs.ModeSymlink != 0 || !fi.IsDir() {
			return fmt.Errorf("unsafe archive path %q passes through %q", target, cur)
		}
	}
	return nil
}

func extractEntry(tr *tar.Reader, hdr *tar.Header, target string) error {
	mode := fs.FileMode(hdr.Mode).Perm() //nolint:gosec // permission bits only
	switch hdr.Typeflag {
	case tar.TypeDir:
		if fi, err := os.Lstat(target); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("unsafe archive path %q is a symlink", target)
		}
		if err := os.MkdirAll(target, 0o755); err != nil { //nolint:gosec // widened to the archive's mode below
			return err
		}
		return os.Chmod(target, mode|0o700) //nolint:gosec // the owner keeps access so the tree can be filled
	case tar.TypeReg:
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil { //nolint:gosec // parents of the copied tree
			return err
		}
		f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|noFollow, mode) //nolint:gosec // target checked by checkNoSymlinkParents
		if err != nil {
			return err
		}
		if _, err := io.Copy(f, tr); err != nil { //nolint:gosec // bounded by the archive the user asked for
			_ = f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
		return os.Chmod(target, mode)
	case tar.TypeSymlink:
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil { //nolint:gosec // parents of the copied tree
			return err
		}
		_ = os.Remove(target)
		return os.Symlink(hdr.Linkname, target)
	default:
		return fmt.Errorf("unsupported archive entry %q (type %c)", hdr.Name, hdr.Typeflag)
	}
}
