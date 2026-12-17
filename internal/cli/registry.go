package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
	"github.com/andrew-codes/backroom/internal/registry"
)

// envInsecure allows plain HTTP to a registry that is not loopback or on a
// private network, for every registry command and the automatic pull in up.
const envInsecure = "BACKROOM_REGISTRY_INSECURE"

func registryOptions(d Deps, insecure bool, chunk int64) registry.Options {
	v := strings.ToLower(os.Getenv(envInsecure))
	return registry.Options{
		Insecure:  insecure || v == "1" || v == "true",
		ChunkSize: chunk,
		Progress:  func(line string) { _, _ = fmt.Fprintln(d.Err, line) },
	}
}

// pullRegistry pulls a registry reference into the store and prints the result.
func pullRegistry(ctx context.Context, d Deps, opts *options, ref string, insecure bool) error {
	store, err := d.Images()
	if err != nil {
		return err
	}
	res, err := d.Registry(registryOptions(d, insecure, 0)).Pull(ctx, store, ref)
	if err != nil {
		return err
	}
	if opts.structured() {
		return writeOut(d.Out, opts.output, map[string]any{"image": res.Entry, "cached": res.Cached})
	}
	_, err = fmt.Fprintf(d.Out, "%s %s\n", ref, res.Entry.Digest)
	return err
}

func pushCmd(d Deps, opts *options) *cobra.Command {
	var (
		insecure, allowPublicWindows bool
		chunk                        string
	)
	cmd := &cobra.Command{
		Use:   "push <name>[:tag] <registry>/<repository>:<tag>",
		Short: "Push a local image to an OCI registry",
		Long: "Push an image from the local store to an OCI registry as an artifact: the manifest plus each file, with large disks split into chunk layers. " +
			"The image digest is printed; pin it as image.digest in backroom.yaml. " +
			"Credentials come from the docker config and its credential helpers, GITHUB_TOKEN for ghcr.io, or BACKROOM_REGISTRY_USERNAME and BACKROOM_REGISTRY_PASSWORD or BACKROOM_REGISTRY_TOKEN for the one registry named in BACKROOM_REGISTRY_HOST. " +
			"Windows images are not redistributable: push refuses a public-looking registry (ghcr.io, docker.io, quay.io and similar) unless --allow-public-windows is given, and the registry must be private.",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			var size int64 = registry.DefaultChunkSize
			if chunk != "" {
				s, err := config.ParseSize(chunk)
				if err != nil {
					return fmt.Errorf("--chunk-size: %w", err)
				}
				size = int64(s) //nolint:gosec // ParseSize caps sizes below 2^63
			}
			store, err := d.Images()
			if err != nil {
				return err
			}
			name, tag := splitImageName(args[0])
			if tag == "" {
				tag = "latest"
			}
			dir, err := store.Resolve(config.ImageRef{Name: name, Tag: tag})
			if err != nil {
				return err
			}
			digest, err := d.Registry(registryOptions(d, insecure, size)).Push(cmd.Context(), dir, args[1], registry.PushOptions{AllowPublicWindows: allowPublicWindows})
			if err != nil {
				return err
			}
			if opts.structured() {
				return writeOut(d.Out, opts.output, map[string]string{"reference": args[1], "digest": digest})
			}
			_, err = fmt.Fprintf(d.Out, "%s %s\n", args[1], digest)
			return err
		},
	}
	cmd.Flags().BoolVar(&insecure, "insecure", false, "allow plain HTTP to a registry that is not on loopback or a private network")
	cmd.Flags().BoolVar(&allowPublicWindows, "allow-public-windows", false, "allow pushing a Windows image to a public-looking registry (Windows images are not redistributable)")
	cmd.Flags().StringVar(&chunk, "chunk-size", "", "largest layer, for example 256MiB (default 128MiB)")
	return cmd
}

// ensureImage resolves the image for c in the local store. A name that starts
// with a registry host and is not in the store is pulled first, so `up` works
// from a clean machine: the digest is verified before the VM first boots and
// an image already in the store is never downloaded again.
func ensureImage(ctx context.Context, d Deps, store image.Store, ref config.ImageRef) (string, error) {
	path, ref, err := findImage(store, ref)
	if err != nil || path != "" {
		return path, err
	}
	if _, err := d.Registry(registryOptions(d, false, 0)).Pull(ctx, store, pullTarget(ref)); err != nil {
		return "", registryErr(ref, err)
	}
	return store.Resolve(ref)
}

// findImage looks for ref in the local store. With no path and no error the
// image is not there and its name starts with a registry host: it is the one
// pullTarget(stored) names, and the store files it under stored.
func findImage(store image.Store, ref config.ImageRef) (path string, stored config.ImageRef, err error) {
	path, err = store.Resolve(ref)
	if err == nil || !errors.Is(err, image.ErrNotFound) || !registry.LooksLikeRegistryRef(ref.Name) {
		return path, ref, err
	}
	if ref.Name, err = registry.RepoName(ref.Name); err != nil {
		return "", ref, err
	}
	if path, err = store.Resolve(ref); err != nil {
		return "", ref, nil
	}
	return path, ref, nil
}

func pullTarget(ref config.ImageRef) string {
	if ref.Digest != "" {
		return ref.Name + "@" + ref.Digest
	}
	return ref.Name + ":" + ref.Tag
}

func registryErr(ref config.ImageRef, err error) error {
	return fmt.Errorf("%w (if %s is a local image rather than a registry, run backroom image import)", err, ref.Name)
}
