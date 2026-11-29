package agent

import "io"

// PackTar writes src, a file or a directory tree, to w as the tar stream cp
// transfers use, with top as the name of the top-level entry (the base name of
// src when top is empty). Drivers that reach the guest without the agent, such
// as wsl2, use it with the guest's own tar.
func PackTar(w io.Writer, src, top string) error { return packTar(w, src, top) }

// ExtractTar unpacks a stream made by PackTar, or by `tar -c` in a guest, to
// dst with the rules of cp, refusing names that leave dst, links and special
// files.
func ExtractTar(r io.Reader, dst string) error { return extractTar(r, dst) }
