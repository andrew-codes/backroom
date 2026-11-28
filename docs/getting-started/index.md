---
title: Getting started
order: 1
---

# Getting started

## Build

You need the Go version named in `go.mod`.

```sh
make build
```

This writes `bin/backroom`. Put it on your `PATH`.

## Define a VM

Create `backroom.yaml` in your project and commit it:

```yaml
version: 1
name: web-tests
image:
  name: ubuntu-24.04
  tag: "1.2.0"
resources:
  cpus: 4
  memory: 8GiB
  disk: 40GiB
mounts:
  - source: .
    target: /work
    readonly: true
ports:
  - host: 8080
    guest: 80
provision:
  - name: install-tools
    run: apt-get update && apt-get install -y curl
```

A fuller example is in [`examples/backroom.yaml`](../../examples/backroom.yaml).

## Validate it

```sh
backroom config validate
```

For machine-readable output, which is what agents should use:

```sh
backroom --output json config validate
```

## What works today

`version` and `config validate` work. Every other command is a stub and exits with code 2 and a "not implemented" error. See the [CLI reference](../cli/index.md).

## Next

Read [config versus image](../concepts/config-versus-image.md) to understand where the image comes from.
