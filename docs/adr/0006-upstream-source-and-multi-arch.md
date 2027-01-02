# 0006. Build from a pinned upstream git commit, and build one image for several architectures

- **Status:** Accepted — 2027-01-02
- **Date:** 2026-12-27 (revision 2, same day: the downsides of revision 1 are addressed and the
  spike has been run)
- **Deciders:** Principal Architect (schema, backend contract); security sign-off for the
  source fetch and the push path (threat model §1.2 names both)
- **Affects:** `nimpack.yaml` schema (`source.git`, `source.overlay`, `image.archs`);
  `internal/types`; `internal/config` validation; `internal/pipeline` (the project directory
  and the source tree become separate); a new `internal/source/` package; `pkg/backend`
  (`BuildOpts`, `BuildResult`, `ImageResult`); `pkg/backend/wolfi`; `internal/update` (one
  scan per architecture); the `build` and `update` CLI flags (`--arch`, `--stage`, `--from`,
  `--fetch-sandbox`, `--push` needing `--tag`); `docs/security/threat-model.md` §9A

## Context

Nimbopacks builds the source tree it is pointed at, for one architecture. Two gaps stop it
from serving repositories that package someone else's software. The first such repository
is `Nimbostack/blockstax-containers`, which builds Hyperledger Fabric images with
hand-written melange and apko files.

**Gap 1: the code to build is not in the repository.** Every blockstax `melange.yaml`
starts with a melange `git-checkout` of `github.com/hyperledger/fabric` (or `fabric-ca`)
at `v${{package.version}}`. Nimbopacks has nowhere to say where the source comes from.
Its pipeline treats one directory as everything: the place `nimpack.yaml` is loaded from,
the root that `tls.ca_cert_paths` must stay inside (CFG-1), the tree packs read in
`Plan`, and the `--source-dir` given to melange (`pipeline.go`, `wolfi.go:91`).

**Gap 2: one architecture, chosen by accident.** `backend.BuildOpts.Platform` exists, but
`pipeline.Build` never sets it, so `wolfi.BuildPackage` always builds `x86_64`
(`wolfi.go:84-87`), on arm64 hosts too. `AssembleImage` then passes apko the first
directory it finds under `packages/` (`builtArch`), so the image can only ever have one
platform. `--push` runs `docker load` and then `docker push` (`wolfi.go:242-249`), and
neither handles a multi-platform index. blockstax publishes `x86_64` and `aarch64` under
one tag.

The invariants that apply:

- **Config-first.** `nimpack.yaml` is the single source of truth. Detection only
  generates it.
- **No nondeterministic inputs.** Wall-clock time, network response order, Go map
  iteration order and the build hostname must not reach the output. (Builds are still not
  byte-reproducible, because of the per-build melange key: ADR-0003.)
- **Language-agnostic core.** No switch-on-language in `types`, `pipeline`, `backend` or
  `pack`. Adding a pack must not need changes to those packages.
- **Repository content must not widen a trust decision** (threat model §2.1).
  `nimpack.yaml` arrives in fork PRs. It may narrow a control, but only an invocation (a
  CLI flag or an environment variable) may widen one.
- **Remote git sources and the push path must be threat-modelled before code merges**
  (threat model §1.2). The entries are in threat model §9A.
- **Schema window.** `schema_version: "1"` is not frozen while `docs/spec/nimpack-v1.md`
  does not exist (threat model §4.1). Every new field is additive and optional.

### Spike results (2026-12-27)

Revision 1 depended on four facts it had not checked. All are now measured. The
versions used were melange v0.64.1, apko v1.5.0, bubblewrap 0.12.0, git 2.56.1, podman
5.8.11, Docker 28.0.0 and qemu-user-static, on Fedora x86_64 with SELinux enforcing.

| # | Question | Result |
|---|---|---|
| SP1 | Does melange's bubblewrap runner build a foreign arch through qemu binfmt? | **Yes.** With `qemu-user-static` registered with the `F` (fix-binary) flag, `melange build --arch aarch64 --runner bubblewrap` succeeded, and the build step saw `uname -m` = `aarch64`. `--runner docker` failed on this host whatever the arch: a native x86_64 build fails the same way, with `Permission denied` creating melange's output directory. SELinux is enforcing, so the likely cause is the bind mount's label (not confirmed). This is an existing problem with the docker runner, not something this ADR introduces. |
| SP2 | What does a multi-arch `apko build` tarball look like, and does it load locally? | It holds an OCI `index.json` and a Docker-format `manifest.json`. `podman load` and `docker load` (Docker 28.0.0, containerd image store) both load it as `<tag>-amd64` and `<tag>-arm64`, and both images run, arm64 under qemu. Docker's classic `overlay2` store was not tested. |
| SP3 | Do source-file mtimes (wall-clock at checkout) reach the APK? | **No.** Every entry in the APK, including the packaged file, has mtime epoch 0. |
| SP4 | Is the digest `apko publish` pushes the same as the tarball `apko build` writes? | **Yes.** Two `apko build` runs from the same inputs were byte-identical. `apko publish` printed exactly one line, `<ref>@sha256:09dc…f2a`. That digest equals `sha256(index.json)` of the built tarball and the registry's `Docker-Content-Digest`. |
| SP5 | Can the fetch run inside bubblewrap, by bare commit, against GitHub? | **Yes.** It used a read-only `/usr`, CA dirs and `resolv.conf`, one writable directory, `--unshare-all --share-net --clearenv`, and no `/home`. Fabric at `1a81040f`: 6.7 s, 118 MB including `.git`. Shallow fetch by commit works, and the `ls-remote` tag check resolves. |

## Decision

### Part A: upstream source

**A1. Schema.** Add an optional top-level `source` block:

```yaml
source:
  git:
    url: https://github.com/hyperledger/fabric                # required
    commit: 1a81040fedf764d63b75361fb1858e730e17074a          # required
    ref: v2.5.10                                              # optional; checked, never trusted
  overlay: overlay/                                           # optional; see A9
```

`source.git` is a block, not a flat `source_url`, so that a later `source.archive` (a
release tarball plus a required sha256) can be added next to it without a breaking change.
Only one fetch method may be set.

**A2. The commit is the pin, and it is required.** A tag can be moved, so a tag-only pin
would make the build's input depend on what the server says today. `commit` must match
`^[0-9a-f]{40}$` (SHA-1) or `^[0-9a-f]{64}$` (SHA-256 object format), in lowercase only.
The commit is the one input. `ref` only catches mistakes, such as bumping the tag but not
the commit. If `ref` is set, the fetch checks that `refs/tags/<ref>` (peeled) or
`refs/heads/<ref>` resolves to `commit`. If it doesn't, the build fails and names both
values.

**A3. Validation at load** (`config.Validate`, threat model CFG-4). These checks run
before anything else:

- `url` is parsed with `net/url`. The scheme must be `https`. The host must be non-empty.
  Userinfo, query and fragment are not allowed, and neither is a leading `-`.
  `ssh://`, `git://`, `file://`, `ext::` and scp-style `host:path` URLs are refused
  (threat model SRC-2).
- `ref`, if set, must match `^[A-Za-z0-9][A-Za-z0-9._/-]{0,254}$`. It must not contain
  `..`, `//` or `@{`, and must not end in `/`, `.` or `.lock`.
- `overlay`, if set, follows the same rule as `tls.ca_cert_paths`: relative, and inside
  the project directory once symlinks are resolved. It is checked in
  `config.ValidateProject`, as CFG-1 is.

**A4. The project directory and the source tree become two things.** The directory
passed to `nimbopacks build` (renamed `ProjectDir` inside `pipeline.BuildOptions`) is
still where `nimpack.yaml`, `.grype.yaml`, `tls.ca_cert_paths` and `source.overlay` are
resolved. When `source.git` is set, the pipeline does this in order:

1. It allocates the per-build work dir with `cache.NewBuildWorkDir` and passes it down as
   `BuildOpts.WorkDir`.
2. It fetches the commit into `<workdir>/source` (A5) and checks the tree (A6).
3. It applies the overlay (A9).
4. It gives that tree to `Pack.Plan(ctx, sourceDir, cfg)` and to `BuildOpts.SourceDir`.

When `source` is absent, nothing changes. Packs don't change at all, because they only
ever see a directory. The fetch is backend-agnostic and lives outside `pkg/backend`.

**A5. The fetch runs in its own bubblewrap sandbox** (threat model SRC-1). `internal/source`
runs the host's `git` inside `bwrap`, in the shape measured in SP5:

- **Read-only:** `/usr`, with the `/bin`, `/lib` and `/lib64` symlinks the distro uses.
  Also, each one bound only if present: `/etc/resolv.conf`, `/etc/pki`, `/etc/ssl`,
  `/etc/crypto-policies`, and the custom CA bundle when CAs are configured.
- **Writable:** a tmpfs on `/tmp`, and `<workdir>/source` mounted as `/src`. Nothing else.
- `--unshare-all --share-net --die-with-parent --new-session --cap-drop ALL`, and an
  environment that is replaced, not inherited (set on the `bwrap` process instead of with
  `--clearenv --setenv`, because a proxy URL can hold a password and arguments show in
  `ps`). The proxy variables (`HTTPS_PROXY`, `ALL_PROXY`, `NO_PROXY`) pass through. The rest is
  `HOME=/nonexistent`, `PATH=/usr/bin`, `GIT_CONFIG_NOSYSTEM=1`,
  `GIT_CONFIG_GLOBAL=/dev/null` (or the credential file from A10), `GIT_TERMINAL_PROMPT=0`
  and `GIT_LFS_SKIP_SMUDGE=1`. The invoking user's home directory, SSH keys, Docker
  credentials and `~/.nimbopacks` do not exist inside the sandbox.

Inside the sandbox:

```
git init -q /src
git <hardening> fetch -q --depth 1 --no-tags --no-recurse-submodules -- <url> <commit>
git <hardening> -c advice.detachedHead=false checkout -q --detach <commit>
git rev-parse HEAD            # must equal commit, or the build fails
git <hardening> ls-remote -- <url> refs/tags/<ref> refs/tags/<ref>^{} refs/heads/<ref>   # only if ref is set
```

`<hardening>` is fixed in code. It is
`-c protocol.allow=never -c protocol.https.allow=always -c http.followRedirects=false
-c credential.helper= -c core.askPass= -c core.hooksPath=/dev/null -c core.fsmonitor=false`,
plus `-c http.sslCAInfo=<bundle>` when CAs are configured (the TLS-2 lesson: every
network client in a build must see the same trust store). Redirects are off so that the
URL fetched is the one written in the config, and so that A7's host list and A10's
credential can't be steered somewhere else. A renamed repository fails, with an error
that says so.

If the server refuses to fetch a bare commit and `ref` is set, the fetch falls back to
`fetch --depth 1 -- <url> refs/tags/<ref>`. The `rev-parse` check still applies.

**No unsandboxed fallback happens without a request.** If `bwrap` is missing, the build
fails, the same way the build runner does (RUN-1). `--fetch-sandbox none` is an
invocation-only flag that runs the same commands directly on the host. It is printed as a
warning, and it does not exist as a `nimpack.yaml` field. Choosing `--runner docker`
does not change the fetch sandbox.

The sandbox is the control that matters here, so no minimum `git` version is enforced.
The recent clone-time RCEs (CVE-2024-32002, CVE-2025-48384) also need submodules, which
are never initialised.

**A6. The tree is checked before anything reads it** (threat model SRC-5). Back on the
host, the fetcher:

- walks `<workdir>/source` with `Lstat`, without following links, and refuses any
  symlink that is absolute or that resolves outside the tree;
- refuses device files, FIFOs and sockets;
- **removes `.git`.**

With `.git` gone, Go's `-buildvcs` stamping and upstream scripts that call `git` can't
read repository metadata the pin does not cover. The supported way for a build to learn
its source is A8's variables.

**A7. Operators can narrow the allowed hosts.** `NIMBOPACKS_SOURCE_HOSTS` is a
comma-separated list of exact hostnames. When it is set, a `source.git.url` host that is
not listed fails the build before the sandbox starts. There is no matching `nimpack.yaml`
field (§2.1). The variable exists for CI runners that can reach internal git servers
(threat model SRC-3).

**A8. The build and the image both record their source.** The backend gets a new
`BuildOpts.Env map[string]string`. Using melange's `--env-file`, it exposes
`NIMBOPACKS_SOURCE_URL`, `NIMBOPACKS_SOURCE_COMMIT` and, when set,
`NIMBOPACKS_SOURCE_REF`. The env file is written in sorted key order. The image gets
`org.opencontainers.image.source = <url>` and
`org.opencontainers.image.revision = <commit>`. Matching keys in `image.labels` override
these, because `ApplyConfig` runs last.

**A9. `source.overlay` puts project files on top of the fetched tree.** This is for
patches, extra config files, or a replacement `core.yaml`. After A6, the directory is
copied over `<workdir>/source` in lexical order. Overlay files replace upstream files
that have the same path. Symlinks in the overlay are refused. File modes are masked to
`0o755` for files with the executable bit and `0o644` for all others. This is narrower
than what a project build does today: without `source`, melange already receives the
whole project directory.

**A10. Private repositories: the credential comes from the invocation, and only for
listed hosts.** `NIMBOPACKS_SOURCE_TOKEN` (and optionally `NIMBOPACKS_SOURCE_USER`,
default `x-access-token`) is used only when `NIMBOPACKS_SOURCE_HOSTS` is also set and
the URL's host is in it. If the token is set without a matching host list, the build
fails, because a token must never go to a host the operator didn't name. The token is
written to a `0600` git config file in the work dir as
`http.https://<host>/.extraHeader = Authorization: Basic <base64(user:token)>`. That
file is bound read-only into the sandbox as `GIT_CONFIG_GLOBAL` and deleted when the
fetch ends. The token is never on a command line, so it doesn't appear in `ps` and
doesn't follow a redirect (A5) (threat model SRC-4).

### Part B: multi-architecture images

**B1. Schema.** Add `image.archs`, a list drawn from a closed enum. In schema "1" the
members are `x86_64` and `aarch64`, the APK names Wolfi publishes.

```yaml
image:
  archs: [x86_64, aarch64]
```

`amd64` and `arm64` are load errors, and the message names the accepted spelling. One
value gets one spelling, as in ADR-0004 A11. Duplicates are a load error. After loading,
the list is put in canonical enum order (`x86_64`, `aarch64`), so the order written in
YAML never changes a generated file or the order of builds.

**B2. Which architectures get built.**

| `image.archs` | `--arch` | Built |
|---|---|---|
| absent | absent | the host's native arch (`amd64` → `x86_64`, `arm64` → `aarch64`; any other host is an error that says to pass `--arch`) |
| absent | set | the `--arch` list |
| set | absent | every arch in `image.archs` |
| set | set | the `--arch` list, which must be a subset of `image.archs`, or the build fails |

**B3. Backend contract** (`pkg/backend`). `BuildOpts` gains `Archs []string`, in
canonical order. `BuildResult.Archs []string` reports what was built. `ImageResult`
gains `SBOMs []ArchSBOM` (each with `Arch` and `Path`, ordered like `Archs`).

The two old fields are deprecated for one release, then removed:

- `BuildOpts.Platform`: if it is set and `Archs` is empty, it means `Archs = [Platform]`.
- `ImageResult.SBOMPath`: it is set to the only SBOM of a single-arch build, and is empty
  for a multi-arch build.

A backend that cannot build a requested arch returns an error. It never builds fewer
archs than requested (the rule ADR-0004 A10 sets for layering).

**B4. wolfi: building the packages.** There is one `melange keygen` per build and then
one `melange build --arch <a>` per arch, run one after another in canonical order and
writing into the same `packages/` directory. On Linux, before the first non-native run,
the backend checks that `/proc/sys/fs/binfmt_misc/qemu-<arch>` is registered. If it
isn't, the build fails at once. The message names the fix (`qemu-user-static` from the
distro, or `docker run --privileged --rm tonistiigi/binfmt --install arm64`) and the
alternative of a native staged build (Part C). The check also requires the `F` flag in
the handler's `flags:` line. Melange's sandbox root is the Wolfi guest filesystem, not
the host's, so the kernel must already have the interpreter open; without `F` it cannot
find it. Bubblewrap builds this way were confirmed in SP1.

**B5. wolfi: assembling the image.** `builtArch` is removed. `apko build` gets
`--arch <a,b>` from `BuildResult.Archs`. A single-arch build produces the same tarball as
today. A multi-arch build produces one tarball holding the OCI index and per-arch
manifests (SP2), and one `sbom-<arch>.spdx.json` per arch. All the SBOMs are returned in
`ImageResult.SBOMs`. The build log says that a local `podman load` or `docker load`
imports the tarball as `<tag>-amd64` and `<tag>-arm64`. Those are OCI platform names,
not APK names.

> B6 is replaced by [ADR-0008](0008-push-the-built-archive.md): a push sends the tarball itself.

**B6. The tarball is always built, and a push must reproduce its digest.** `apko build`
always runs, so every build leaves the tarball and SBOMs that `update` scans. With
`--push`, the backend then runs `apko publish` with the same config, packages and archs.
It parses apko's single `<ref>@sha256:<hex>` output line and compares the digest with
`sha256(index.json)` from the tarball. If they differ, the build fails and names both
digests. SP4 measured them equal. The check turns any future apko change that breaks
this into an error, instead of a pushed image whose SBOM was never scanned.
`ImageResult.Digest` is set to the checked digest. The `docker load` and `docker push`
path is removed.

The push happens before the comparison, so on a mismatch the tag already points at the
unchecked image. The error says so and names the pushed and the built digest. It does not
know which digest the tag had before, so a pipeline that may need to roll back must record
that digest before it pushes.

**B7. `--push` needs `--tag`.** Without `--tag`, the default tag comes from
`project.name`, which lets repository content choose where an image is pushed (the CFG-2
crossing). Under §2.1 the push destination belongs to the invocation. No working setup
breaks: the old default `<name>:latest` resolves to `docker.io/library/<name>`, the
namespace reserved for Docker Official Images, so pushing there already failed. Builds
without `--push` keep the default tag. Registry credentials are still ambient (the Docker
config keychain, as before). Threat model REG-1 records this and its disposition.

**B8. `update` scans every arch.** `buildForScan` scans each entry of `ImageResult.SBOMs`.
Results are labelled by arch the way monorepo artifacts are labelled. The exit code is
the worst severity across arches, using the existing rule. `--sbom <path>` scans
one file per flag, and may be repeated. Repeated `--sbom` follows the same per-arch
reporting and worst-severity rule, which lets a staged build (Part C) scan its SBOMs.

### Part C: staged builds on native runners

Emulating Fabric's Go build under qemu is slow: the `peer` build took 82 s natively, and
under emulation on the same machine it was still running after 26 minutes, when it ran out
of space in `/tmp` and failed. Part C lets each architecture build
natively on its own runner and merges the results. That is possible because apko's output
depends only on its inputs (SP4).

**C1. `nimbopacks build --stage packages --arch <one> -o <dir>`** runs the steps up to
and including melange (fetch, check, overlay, plan, `melange build`). It then writes:

- `<dir>/packages/<arch>/`: the APKs and the signed `APKINDEX`;
- `<dir>/melange-<arch>.rsa.pub`: the public half of that run's ephemeral key. The arch is
  in the name because apko finds a key by its file name, so two stages must not share one;
- `<dir>/stage.json`, in canonical JSON with sorted keys:
  `{schema, project.name, project.version, source.commit, arch,
  plan_sha256, source_sha256, key_file}`, where `plan_sha256` is the sha256 of the generated
  `melange.yaml` and `source_sha256` identifies the files that were built, after the overlay.

**C2. `nimbopacks build --stage image --from <dir> [--from <dir>…] [--push --tag …]`**
loads the config and re-runs fetch, check, overlay and plan. Plan is deterministic, and
the fetch is cheap (SP5). It then requires all of the following, or fails:

- every `stage.json` has the same name, version and commit as the config;
- every `plan_sha256` equals the regenerated plan's hash, which proves every runner built
  the same plan;
- every `source_sha256` equals the digest of the source tree prepared for this command, so
  stages built before and after a change to local or overlay files are not combined;
- the archs are pairwise distinct;
- the union of the archs follows B2's rules.

It merges the `packages/<arch>/` trees, passes every stage's public key to apko with
`--keyring-append`, and continues from B5.

**C3. Trust.** Each stage's APK signature is made with a key that travels in the same
directory, so the signature shows that the files are unchanged since signing, not who
produced them. A stage directory's integrity rests on whatever carried it between
runners (the CI artifact store). `--from` is an invocation flag, so the operator chooses
what to trust (threat model SRC-6).

### Out of scope

Signing images with cosign, image `paths` (directories created with set ownership), and
configurable account names and GIDs. blockstax needs all three. Each changes how an image
is signed or assembled, so each gets its own ADR. A source cache is not built: SP5
measured the per-build fetch of Fabric at 6.7 s, which does not justify a new integrity
surface in the shared cache root (TB-6). `nimbopacks init` against a remote URL is also
out of scope.

### Changes made while implementing

- **A3:** the URL is also limited to letters, digits and `. _ ~ / + % @ -`, because it
  reaches an env file and an annotation as well as `git`.
- **A5:** `http.sslCAInfo` replaces git's trust store, so the bundle holds the system roots
  followed by the custom CAs. apko gets the same bundle in `SSL_CERT_FILE`, since it now
  contacts the registry itself. The fetch has a 15-minute limit.
- **A6:** links are resolved with `os.Root`, not by cleaning each path: two links that each
  look contained can escape together. The check runs again after the overlay.
- **A7:** an entry matches the default port only; another port needs `host:port`. A variable
  that is set but empty is an error, so a missing CI variable cannot remove the limit.
- **A9:** the overlay must be a subdirectory, and must not contain `.git`.
- **B4:** if `binfmt_misc` is not visible, as in many CI containers, the build warns and
  continues instead of failing.
- **B8:** a finding that is identical in several archs is listed once, with all of them.
- **C2:** `plan_sha256` covers the plan before a CA install step is added. With `image.archs`
  or `--arch` set, the stages must cover exactly those archs; a missing one is an error.
  `source_sha256` was added in review, because the commit and the plan do not change when a
  local or overlay file does. It covers paths, contents, executable bits and symlink
  targets. It leaves out `.git`, empty directories, and stages and images that nimbopacks
  wrote into the project directory.

### Worked example: blockstax `hyperledger-fabric/peer`

```yaml
schema_version: "1"
project:
  name: hyperledger-fabric-peer
  version: 2.5.10
source:
  git:
    url: https://github.com/hyperledger/fabric
    ref: v2.5.10
    commit: 1a81040fedf764d63b75361fb1858e730e17074a
build:
  pack: golang
  command: |
    set -eux
    PKG=github.com/hyperledger/fabric/common/metadata
    GOBIN=${{targets.destdir}}/usr/local/bin go install -buildvcs=false -ldflags "\
      -X $PKG.Version=2.5.10 -X $PKG.CommitSHA=$NIMBOPACKS_SOURCE_COMMIT \
      -X $PKG.BaseDockerLabel=org.hyperledger.fabric" ./cmd/peer
    mkdir -p ${{targets.destdir}}/etc/hyperledger/fabric
    cp -r sampleconfig/msp sampleconfig/core.yaml ${{targets.destdir}}/etc/hyperledger/fabric/
image:
  archs: [x86_64, aarch64]
  entrypoint: peer node start
  env:
    FABRIC_CFG_PATH: /etc/hyperledger/fabric
```

```
# local, native only
nimbopacks build hyperledger-fabric/peer --arch x86_64

# CI, one job per arch on a native runner (ubuntu-latest and an arm64 runner)
nimbopacks build hyperledger-fabric/peer --stage packages --arch "$ARCH" -o stage-$ARCH
# CI, one job after both, with the stage-* artifacts downloaded
nimbopacks build hyperledger-fabric/peer --stage image --from stage-x86_64 --from stage-aarch64 \
  -o out --push --tag docker.io/nimbostack/hyperledger-fabric-peer:2.5.10
nimbopacks update hyperledger-fabric/peer --check --sbom out/sbom-x86_64.spdx.json --sbom out/sbom-aarch64.spdx.json
```

## Consequences

**Good:**

- Repositories that package third-party software become a supported shape, and packs do
  not change.
- Upstream source is pinned to a commit, and a moved tag fails the build. That is
  stricter than blockstax's current tag-only `git-checkout`.
- Attacker-chosen repository content is parsed inside a sandbox that cannot see the
  user's home directory, credentials or cache.
- Private repositories work, and the token stays off command lines and only goes to hosts
  the operator listed.
- Local files can be overlaid without giving up the pin.
- arm64 hosts build native images by default. This fixes the `Platform` field that was
  never set.
- Multi-arch images get one SBOM and one CVE scan per arch. The pushed digest is checked
  against the tarball whose SBOMs were scanned, and every build leaves a tarball.
- Native per-arch CI is supported, so emulation is optional rather than required.
- `--push` can no longer send an image to a destination chosen by the repository.

**Bad:**

- Builds that use `source` need `bwrap` on the host. macOS developers (who have no
  bubblewrap) must pass `--fetch-sandbox none` and accept an unsandboxed fetch, or build
  on Linux.
- `git` is still a host dependency, run from the host's `/usr` inside the sandbox.
  `toolchain` does not manage it.
- `.git` is removed from the fetched tree, so upstream build scripts that call `git`
  (`git describe`, a `Makefile` that reads `git rev-parse`) fail. They must use
  `$NIMBOPACKS_SOURCE_COMMIT`.
- Every build fetches again, about 7 s and 118 MB for Fabric. This is accepted (see Out
  of scope).
- On a digest mismatch, the tag has already moved before the check fails (B6).
- Staged builds trust the CI artifact store to carry stage directories intact. The APK
  signatures do not prove which runner built them (C3).
- `docker load` of a multi-arch tarball is tested only with Docker's containerd image
  store, not the classic `overlay2` store.
- Emulated builds need `--runner bubblewrap`. `--runner docker` failed on an
  SELinux-enforcing Fedora host for every arch, native included (SP1). That is an
  existing problem, to be filed separately.
- `BuildOpts.Platform` and `ImageResult.SBOMPath` are deprecated and then removed from
  public types in `pkg/backend`. No out-of-tree backend is known.
- A10 adds a secret-handling path that must be reviewed, and kept reviewed, as one.
- The CLI gains `--arch`, `--stage`, `--from` and `--fetch-sandbox`.
- **Older binaries ignore `source` and build the project directory instead.** The loader only
  warns about unknown fields. Revision 2 wrongly said it rejects them. A project that uses
  `source` should pin a nimbopacks version that supports it.

**Neutral:**

- `tls.ca_cert_paths`, `.grype.yaml`, `update.grype_config` and `source.overlay` keep
  resolving against the project directory, never against the fetched tree.
- Checkout mtimes are wall-clock, but SP3 showed they don't reach the package.

## Alternatives considered

**Fetch inside melange's build sandbox with `git-checkout` and `expected-commit`.** This
is what Wolfi does, and it would need no host `git`. Rejected because `Pack.Plan` and
`Detect` read the source tree on the host. The go pack's `findEntrypoint` and the other
packs' manifest readers would see an empty directory. Making it work would mean core code
injecting a melange-specific pipeline step, which leaks the backend into `pipeline`. A5
gets the isolation in its own sandbox instead.

**Host `git` without a sandbox, protected by a minimum version** (revision 1). Rejected
once SP5 showed the sandbox costs nothing measurable. A minimum version only protects
against bugs that are already known.

**Use go-git instead of the system `git`.** Rejected: it is a large, hard-to-reverse
dependency with its own path-traversal CVE history, and it would parse hostile repository
content inside the nimbopacks process. That process is not sandboxed, so this is the
opposite of A5.

**A source archive (download a tarball and check its sha256).** Deferred rather than
rejected, as a sibling `source.archive`. GitHub's generated archives are not guaranteed
to be byte-stable (their checksums changed once in 2023 and broke pinned builds), and
blockstax pins tags, not release assets.

**Allow a tag without a commit.** Rejected: the input would then be whatever the server
says that day.

**Allow `ssh://` and the operator's credential helpers.** Rejected: the repository would
decide when the operator's ambient keys are used (§2.1). A10 gives private repositories
an explicit, per-host credential instead.

**A shared, content-addressed source cache, checked with `git fsck`.** Not built: 7 s
per Fabric build does not pay for a new integrity surface in TB-6. If a much larger
upstream changes that, the cache can be added without a schema change.

**Keep `.git` in the tree.** Rejected: Go would stamp VCS metadata from it unless every
build passes `-buildvcs=false`, and it gives build scripts a second, uncovered source of
truth next to A8.

**Push with `apko publish` alone and skip the tarball** (revision 1). Rejected after SP4:
building first costs a few seconds and gives `update` a tarball and SBOMs that are proven
to be the pushed image.

**Accept `amd64` and `arm64` as aliases.** Rejected: two spellings for one value, against
the precedent of ADR-0004 A11.

**`image.archs` only, or `--arch` only.** Config-only would make every local build of
blockstax an emulated two-arch build. CLI-only would put a property of the image outside
`nimpack.yaml`, against config-first. B2's subset rule keeps both.

**Cross-compile with `GOARCH` instead of emulating or staging.** Rejected: it is
language-specific, so it would put a Go switch into the backend, and it breaks for cgo
builds such as `fabric-ca`'s `-linkmode external -extldflags -static`.

**Merge per-arch images with `crane index append` instead of re-running apko over merged
packages.** Rejected: it would need crane as a fourth managed tool, and the SBOMs would
come from separate apko runs instead of the one that produced the index.

## Verification

**Before code merges:** threat model §9A entries SRC-1 to SRC-6 (Parts A and C) and REG-1
(B6, B7) are reviewed and signed off.

**Still open:** `docker load` on Docker's classic `overlay2` image store, and the cause of
the docker-runner failure under SELinux (SP1). Neither blocks this design.

**Tests:**

- Table tests for A3: every refused scheme including `ext::` and scp-style, userinfo,
  query, leading `-`, uppercase or short commits, the ref rules, and an overlay outside
  the project directory.
- A fake exec seam asserts that the fetch runs under `bwrap` with the A5 mount set,
  the replaced environment, and that every `git` call carries the hardening
  flags and `--`. A missing `bwrap` fails unless `--fetch-sandbox none` is passed.
- A sandbox test (Linux CI, bwrap present) checks that the fetch process cannot read a
  canary file placed in `$HOME`.
- A `ref` mismatch and a `rev-parse` mismatch each fail the build. A tree with an
  escaping symlink, an absolute symlink or a FIFO is refused, and `.git` is gone after the
  fetch.
- A10: a token without `NIMBOPACKS_SOURCE_HOSTS` fails. The token appears in no recorded
  argv. The credential file is `0600` and is deleted after the fetch.
- Determinism: every ordering of `image.archs` produces byte-identical `melange.yaml`,
  `apko.yaml`, env file and `stage.json`.
- B2's table, row by row, including a subset violation and an unsupported host arch.
- B6: a fake apko that reports a different digest fails the build. `--push` without
  `--tag` is an error.
- C2: each rejection (commit, plan hash, source hash, duplicate arch, arch outside `image.archs`).
- `update` with two SBOMs reports per arch and exits with the worst severity.
- Integration, network-gated in CI: fetch Fabric at the pinned commit, build `peer` as two
  native stages, merge them, push to a local registry, and check B6's digest equality,
  both SBOMs and the two OCI annotations.
