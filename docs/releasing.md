# Releasing

A tag makes a release, with no other approval. Push one tag at a time:

| Tag | On | Published as | Who can push it |
|---|---|---|---|
| `vX.Y.Z-dev.N`, `vX.Y.Z-rc.N`, N from 1 | `program/componentization` | a GitHub pre-release, never marked latest | anyone with write access to this repository |
| `vX.Y.Z` | `main` | a release | only whom the repository's rule `release tags reserved` lets by: an admin of the organization, and the one GitHub app it names |

These are the relay's rules too. A second rule, `tags immutable`, lets nobody
move or delete a tag.

Versions start at 1.0.0: the first pre-release is `v1.0.0-dev.1`.
[`release.yml`](../.github/workflows/release.yml) refuses any other tag, and a
tag on another branch, before it builds anything. The version is the tag's
without its `v`: `make build VERSION=<version>` puts it in the driver, whose
`describe` gives it, and with it the [installation page](installation.md) at
that tag. A build without `VERSION` is version `dev`.

## What a release holds

| File | What |
|---|---|
| `warden-driver-firecracker-linux-amd64` | The driver itself, for the one host it runs on, x86-64 Linux |
| `registry-entry-firecracker-linux-amd64.json` | Its entry for a driver registry: what its `describe` states, its address in the release and its SHA-256 digest |
| `third-party-licenses.txt` | The offer of the source below, then the licence texts of everything in the driver |
| `warden-driver-firecracker-sources.tar` | The source of the GPL programs in the driver, below |

GitHub's x86-64 Linux builds the driver, compiling its guest kernel, runs the
driver contract's static checks on it and makes its entry by running its
`describe`. That exact file is published.

A tag is never moved and a published release never replaced: a fault is fixed
by a new version.

## Before tagging

1. Run `ci` again on the branch's last commit, from the Actions page. Its
   `build` job downloads the pinned Alpine package, `busybox-static`, each time,
   and Alpine keeps only a branch's current one. If it is gone, the job fails
   naming it: move its pin first, by an ordinary change ("When Alpine has removed
   the package"). Alpine can still move between this and the tag.
2. Tag that commit and push the tag, alone:

   ```sh
   git tag v1.0.0-dev.1 <commit>
   git push origin v1.0.0-dev.1
   ```

## The source

The driver holds a Linux kernel, compiled here, and Alpine's BusyBox, which are
under the GPL. Every release links their source and offers it for three years,
and the offer must hold when a link no longer does: so the release has the source
itself, as `warden-driver-firecracker-sources.tar`, and nobody keeps another copy.

The workflow makes that file with
[`tools/firecracker-vm/fetch-sources.sh`](../tools/firecracker-vm/fetch-sources.sh),
which downloads what
[`tools/firecracker-vm/sources`](../tools/firecracker-vm/sources) pins, Alpine's
recipes and the upstream files, checks each, and puts the kernel's script and
configuration beside its source. A file that cannot be had stops the release, so
that none is published with a link that is already dead.

A request comes as an issue here: answer it with that file of the release. For
those three years, do not delete a release.

## A dry run

Label a pull request `release`: the workflow runs everything but the tag's
check and the publishing, on the pull request's own head, and again at each
push, which cancels the run of the older head. Its version is `0.0.0-dryrun`,
and its entry names an address that does not exist. The files are kept for 14
days, as the run's artifact `release`:

```sh
run=$(gh run list -w release.yml -c "$(git rev-parse HEAD)" -L 1 --json databaseId -q '.[0].databaseId')
gh run download "$run" -n release -D release
chmod +x release/warden-driver-firecracker-*
```

## A failed run

Run it again from the Actions page with **Re-run failed jobs**. The publish job
takes the files the other jobs left, and replaces a draft that a failed run
left. A fault in the code needs a new version: the one that failed stays unused.

### When Alpine has removed the package

`make build` stops, naming the package, and nothing is published: no other
version or place is tried. In `tools/firecracker-vm`, set the current package's
version and checksum in `build-initramfs.sh`, and its source in `sources` and
`source-offer.txt`; the script refuses a package that `sources` does not have,
and `make test` holds the three files together. That is an ordinary change, which
`linux-kvm` validates, since it changes what builds boot. Then tag the next
version.

A published release is not affected: its driver holds BusyBox already.

The kernel's source does not go away like this: kernel.org keeps every version.
Its pin, in `build-kernel.sh`, moves with `sources` and `source-offer.txt` too.
