# Box, Sweet Box

`bsb` launches podman sandboxes ("boxes") for agent CLIs. Boxes are declared
in home-manager; each box's spec is rendered to JSON and embedded into a
single `bsb` binary at build time, so the installed tool needs no runtime
configuration. Containers are named `bsb-<box>-<slug>-<digest>` and carry the
labels `app=bsb` and `box=<name>`.
