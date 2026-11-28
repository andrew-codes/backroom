# 0002 - Config is separate from the image

Status: accepted (captain). Inspired by hobo (macOS only).

- `backroom.yaml` is versioned in the user's repo. It customizes a VM: name, resources, mounts, ports, provisioning.
- It references a base image by name plus tag and/or digest. It never contains or distributes the image.
- Images are built or fetched into a local image store by `backroom image` commands. This repo ships no images.
- Consequence: the same config works with any compatible image, and a digest pins reproducibility.
