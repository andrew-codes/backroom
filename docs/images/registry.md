---
title: Registry images
order: 6
---

# Registry images

An image bundle can live in an OCI registry: your own Harbor, Zot or `distribution`, or ghcr.io. `backroom image push` uploads it, `backroom image pull` downloads it, and `backroom up` pulls it for you when it is not on the machine yet. The registry is only a distribution channel: what boots is the same [bundle](index.md#the-image-bundle) as for `image import`.

## Windows images must stay private

A Windows image is not redistributable. Never put one in a public repository.

- The registry that holds a Windows image must be private, and so must the repository.
- backroom never publishes one by default. `image push` refuses a Windows image when the registry is a public-looking one (docker.io, ghcr.io, quay.io, gcr.io and `*.pkg.dev`, public.ecr.aws, registry.gitlab.com) and tells you why. Pass `--allow-public-windows` only if you have checked that the repository is private. ghcr.io repositories are created private, but one click makes them public, which is why it is on the list.
- backroom cannot tell a private registry from a public one by its address. A self-hosted registry is not refused. Check its project or repository visibility yourself.
- `pull` and `up` never push anything.

## Reference an image in `backroom.yaml`

Put the registry host in `image.name` and pin the digest `push` printed:

```yaml
image:
  name: ghcr.io/acme/ubuntu-dev
  digest: sha256:<digest printed by push>
```

A tag works too (`tag: "1.0"`), but a digest is exact and a tag can move. When both are set the digest wins. A registry on a port is written `localhost:5050/team/img`. A name without a host (`minimal`, `org/img`) is a local-store name, as before.

`up` looks in the local store first. Only when the image is missing and the name has a registry host does it pull, verifying every chunk and the manifest digest, and then boots from the store. An image already in the store is never downloaded again, and nothing is checked against the registry once it is cached, so a pinned config works offline after the first pull. `doctor --config` looks only in the local store, so run `backroom image pull <ref>` before it, or it reports the image as missing.

`backroom doctor --config` looks in the same two places. For an image that is only in the registry it reads the manifest, which is a few small requests, checks it against the definition and the host, and leaves the disk where it is.

## Push

```sh
backroom image import ./win11.tar.gz win11:1 --digest sha256:<hex>
backroom image push win11:1 harbor.example.com/vm-images/win11:1
# harbor.example.com/vm-images/win11:1 sha256:<image digest>
```

The target is `<registry>/<repository>:<tag>`. The printed digest is the OCI manifest digest and is what `image.digest` and `image pull ...@sha256:...` take. It differs from the digest of the archive you imported, because the registry stores the bundle as separate layers.

- `--chunk-size 256MiB` sets the largest layer (default 128MiB). Raise it for a registry with a layer count limit, lower it for a flaky link.
- A layer the registry already has is not uploaded again, so repeating an interrupted push continues rather than restarts, and pushing a new tag of an unchanged disk is fast.

## Pull

```sh
backroom image pull harbor.example.com/vm-images/win11@sha256:<digest>
backroom image pull ghcr.io/acme/ubuntu-dev:1.0
```

A pull stores the image under its registry name, so `backroom image ls` lists `harbor.example.com/vm-images/win11`.

- Every chunk is checked against its digest as it arrives, and a chunk that does not match is refused. The manifest must match the digest in the reference. A failed pull leaves nothing in the store.
- A pull by tag costs one request to learn the digest. If the image with that digest is already stored, nothing else is downloaded.
- With `--output toon` or `--output json` the result is `{"image": {...}, "cached": false}` (shown as JSON; TOON carries the same data); progress goes to stderr.

## Large disks and resuming

A 10 to 20 GB disk is split into chunk layers (128MiB by default), pushed and pulled one chunk at a time. A pull writes each verified chunk straight to its place in a staging directory under the image store (`tmp/pull-<digest>`) and records it. If the pull is interrupted (Ctrl-C, a dropped connection, a reboot), run the same command again: it prints `resuming: N of M bytes already downloaded` and fetches only the chunks that are missing. The most a retry repeats is one chunk. A chunk that fails is retried up to three times before the pull gives up. The staging directory is removed after a successful pull. You need free space for one copy of the image, not two.

Run one pull of an image at a time.

## Credentials

backroom looks for credentials in this order:

1. `BACKROOM_REGISTRY_TOKEN`: a bearer token sent as is. Only used for the registry named in `BACKROOM_REGISTRY_HOST`.
2. `BACKROOM_REGISTRY_PASSWORD` with `BACKROOM_REGISTRY_USERNAME` (default user `backroom`): basic authentication. A personal access token or robot-account secret goes in the password. Only used for the registry named in `BACKROOM_REGISTRY_HOST`.
3. `GITHUB_TOKEN` for `ghcr.io` only, with `GITHUB_ACTOR` as the user (default `backroom`). The token needs `read:packages`, and `write:packages` to push.
4. The Docker config: `$DOCKER_CONFIG/config.json` or `~/.docker/config.json`, including `credHelpers` and `credsStore`. `docker login harbor.example.com` is enough, and so is a credential helper such as `docker-credential-osxkeychain`.
5. Anonymous, for a public registry.

`BACKROOM_REGISTRY_TOKEN`, `BACKROOM_REGISTRY_PASSWORD` and `BACKROOM_REGISTRY_USERNAME` apply to the single host set in `BACKROOM_REGISTRY_HOST` (for example `harbor.example.com`). With it unset, or for any other host, they are ignored, so a `backroom.yaml` that names another registry never receives them. Use the Docker config when you work with several registries. backroom never writes credentials anywhere.

## Plain HTTP

A registry on loopback, on a private network address or at a `.local` name is reached over plain HTTP when it does not speak TLS. Anything else needs HTTPS. For a lab registry elsewhere, pass `--insecure` to `image push` or `image pull`, or set `BACKROOM_REGISTRY_INSECURE=1` (it also applies to the pull inside `up` and to `doctor --config`).

## Try it against a local registry

```sh
docker run -d --name registry -p 127.0.0.1:5050:5000 registry:3
backroom image push minimal:1.0 localhost:5050/team/minimal:1.0
backroom image pull localhost:5050/team/minimal:1.0
```

The example pushes `minimal:1.0`, so build or import that image first. `backroom image ls` lists the images on your machine.

The example uses port 5050 on purpose. On macOS the AirPlay Receiver listens on port 5000, so a registry there makes push and pull fail with a TLS handshake timeout or a 403. Pick another port, or turn AirPlay Receiver off in System Settings.

## The artifact format

For tools that want to read it: the registry holds an OCI image manifest with config media type `application/vnd.backroom.image.config.v1+json`. Each layer has media type `application/vnd.backroom.image.file.v1` and the annotations `org.opencontainers.image.title` (the file name), `org.backroom.image.chunk.offset` and `org.backroom.image.file.size`. Layers of one file are consecutive and contiguous. `manifest.json` is always a file. Only the files the manifest names are pushed.

## Not supported

- Ranged requests inside a chunk: an interrupted chunk is downloaded again from its start.
- Parallel chunk downloads: chunks come one after another.
- Signature verification (cosign). The digest is the integrity check, so pin one.
