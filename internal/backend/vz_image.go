package backend

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/andrew-codes/backroom/internal/ipsw"
	"github.com/andrew-codes/backroom/internal/vzstore"
)

// PullImage builds the base image "name[:tag]" by installing macOS from a
// restore image: opts.Source (a local .ipsw path or an https URL), else the
// latest one Apple offers for this Mac. The restore image is cached by digest
// and the install runs headless. The result still needs the one-time guest
// setup in docs/backends/macos.md before it is agent_ready.
func (v *vz) PullImage(ctx context.Context, ref string, opts PullOptions) error {
	name, tag, _ := strings.Cut(ref, ":")
	tag = orDefault(tag, "latest")
	if !vzstore.ValidName(name) || !vzstore.ValidName(tag) {
		return fmt.Errorf("invalid image reference %q: want name[:tag]", ref)
	}
	say := opts.Progress
	if say == nil {
		say = func(string) {}
	}
	dest := v.store.ImageDir(name, tag)
	if _, err := os.Stat(dest); err == nil {
		return fmt.Errorf("image %s:%s already exists at %s; remove it to rebuild", name, tag, dest)
	}
	host, err := v.sys.HostBinary()
	if err != nil {
		return err
	}

	cache := &ipsw.Cache{Dir: v.store.IPSWDir(), Client: v.httpClient}
	var entry ipsw.Entry
	switch {
	case opts.Source != "" && !strings.HasPrefix(opts.Source, "https://"):
		say("importing restore image " + opts.Source)
		entry, err = cache.Import(opts.Source, opts.SHA256)
	default:
		url := opts.Source
		if url == "" {
			out, lerr := v.sys.Run(ctx, host, []string{"latest"}, nil)
			if lerr != nil {
				return fmt.Errorf("look up the latest restore image: %w", lerr)
			}
			url = strings.TrimSpace(string(out))
		}
		say("fetching restore image " + url)
		last := -1
		entry, err = cache.Fetch(ctx, url, opts.SHA256, func(done, total int64) {
			if total > 0 && int(done*100/total)/5 != last {
				last = int(done*100/total) / 5
				say(fmt.Sprintf("download: %d%% of %d MiB", done*100/total, total>>20))
			}
		})
	}
	if err != nil {
		return err
	}
	if entry.Cached {
		say("restore image already cached and verified: sha256 " + entry.SHA256)
	} else {
		say("restore image sha256 " + entry.SHA256)
	}

	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dest), ".build-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	if _, err := v.sys.Run(ctx, host, []string{"install", "--ipsw", entry.Path, "--out", tmp}, say); err != nil {
		return fmt.Errorf("install macOS: %w", err)
	}
	var img vzstore.Image
	if err := vzstore.ReadJSON(filepath.Join(tmp, vzstore.ImageFile), &img); err != nil {
		return err
	}
	img.Name, img.Tag, img.IPSWSHA256 = name, tag, entry.SHA256
	if err := vzstore.WriteJSON(filepath.Join(tmp, vzstore.ImageFile), img); err != nil {
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("image %s:%s appeared while building", name, tag)
		}
		return err
	}
	say(fmt.Sprintf("image %s:%s installed (macOS build %s) at %s", name, tag, img.Build, dest))
	return nil
}
