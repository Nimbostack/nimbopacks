# Changelog

Notable changes, newest first. This project follows [semantic versioning](https://semver.org/);
while the major version is 0, a change to the configuration surface is a minor bump.

## Unreleased

- **New: `nimbopacks push --image <image.tar> --tag <ref>`** pushes an image that was already built, so what you
  scanned is what you push. Before, a separate push step assembled the image again and could get newer packages.
  `build --push` now sends the archive it built too, and a failed push leaves the tag where it was. Add
  `--digest` to refuse any other image than the one you built. (ADR-0008)
- **Security: a registry login is never sent over plain HTTP to another machine.** Before, `--push` to a private
  address could fall back to HTTP. A registry that needs a login now needs HTTPS.
- **Changed: `CGO_ENABLED` and `GOFLAGS` under `build.options` now work for Go.** The Go templates have always
  set `CGO_ENABLED: "0"`, but it was ignored and cgo was on. **If your Go application needs cgo** (for example
  `mattn/go-sqlite3`), set `CGO_ENABLED: "1"`, or it can build and then fail when it runs.
  `-ldflags` inside `GOFLAGS` still has no effect; use `build.command` for that.
- **Fixed: a build no longer packs an earlier image into the new one.** With `-o output` inside the project, the
  second build copied `output/image.tar` and its SBOM into the image. Images, SBOMs and stages that nimbopacks
  wrote are now left out of the source, in any directory, and the build lists them. Your own files next to them
  are kept. A build that fails while it assembles the image now removes the earlier image from its output
  directory.
- **`LICENSE` is now the official Apache License 2.0 text.** The earlier file was meant to be that license, but
  several clauses were worded differently and the appendix was incomplete.
- **Sample apps use dependency versions with security fixes:** gRPC for Go 1.86, NestJS 11, Next.js 15 with
  React 19, Django 5.2 and Vite 6.
- **Sample READMEs load the image before running it** and use the name it is loaded under.
- **The docs and `build --help` no longer say builds are reproducible.** Two builds of the same source give the
  same application but different image digests. Nothing about the build changed. (ADR-0003)
- **Fixed: `init --detect` and `detect` find .NET projects when run inside the project.** They skipped the current
  directory. They also tell a Web API from a minimal API, and recognise Hugo sites.
- **Fixed: generated configs start the right program.** Node configs use the script that `npm start` runs, without
  its Node options such as `--require`. .NET configs use the name of the project file. Before, a plain JavaScript
  Express image stopped with "Cannot find module", and a .NET project in a directory with another name would
  have failed too.
- **Fixed templates:** `dotnet-webapi` and `dotnet-minimal-api` did not install the .NET SDK and could not build, and
  `node-nextjs` images stopped with "Cannot find module '/app/server.js'". `node-express`, `node-fastify` and
  `node-hono` also build TypeScript. No Node template needs a lockfile.
- **Fixed: the image always installs the package that was just built,** by exact version and from the local repository.

## 0.3.0 — 2027-01-02

### Upgrading from 0.2

**Security fixes that change behavior.** Each one closes an item in `docs/security/threat-model.md`.

- **CA paths in `nimpack.yaml` must stay inside the project.** `tls.ca_cert_paths`, `tls.ca_dir_path` and
  every file in that directory must resolve, symlinks included, to a path inside the project directory. A
  config naming `/etc/ssl/internal/proxy-ca.pem` now fails validation; pass it with
  `nimbopacks build --ca-cert <path>` or `NIMBOPACKS_CA_CERT` instead. A config may come from a repository you
  did not write, and before this it could read any file on the build host into the image. (CFG-1)
- **CA files must contain only certificates.** Each file must hold PEM `CERTIFICATE` blocks that parse as
  X.509. A private key or any other content fails the build instead of being copied into the image. (CFG-1)
- **`tls.insecure: true` is rejected.** It never disabled verification; it was parsed and ignored. Remove the
  key and trust the CA instead. `insecure: false` and an absent key still load. (TLS-1)
- **No automatic fallback to Docker.** Without bubblewrap, `build` and `update` now fail and say so, instead
  of quietly running melange under the host's root Docker daemon. Pass `--runner docker` to choose it. Every
  build prints the runner it uses. (RUN-1)
- **The toolchain is pinned and always verified.** `toolchain install` downloads the melange, apko and grype
  versions this release pins, by exact asset name, and checks each against a SHA-256 built into the binary.
  An unpinned `--melange-version`, `--apko-version` or `--grype-version` needs its digest via the matching
  `--*-sha256` flag. `toolchain upgrade` moves to the pinned versions; it no longer follows the latest
  release. (TCH-1, TCH-2)
- **`nimpack.yaml` is validated before every build and scan.** The validator existed but nothing called it,
  so a config it would reject used to build. `nimpack.yaml` files over 1 MiB are refused. (CFG-4)

- **`--push` needs `--tag`.** The default tag comes from `project.name`, so a config could choose where your
  credentials push. (REG-1)
- **`--push` no longer uses Docker.** apko pushes directly, with the same `docker login` credentials, and the
  build fails if the pushed digest differs from the tarball that was built.
- **The default architecture is this machine's own**, instead of always x86_64. On an arm64 host, pass
  `--arch x86_64` for the old result.

- **`update` also scans the image, so builds that passed `--check` may now fail.** apko's SBOM does not list
  the libraries inside an application, so a vulnerable Go module, JAR, npm package or Python wheel used to
  pass as "No CVEs found". (ADR-0007)
- **JSON report:** `latest_version` is set only when one version fixes every CVE of a package. The new `fixes`
  field has the fix versions of each CVE, and `type` the kind of package. The table format has a new TYPE
  column. (ADR-0007)
- **A project's `.grype.yaml` is used wherever `update` is run from**, and `update.grype_config` is relative
  to the project. Before, `nimbopacks update <dir>` ignored the first and could not find the second.

### Added

- `update --image <image.tar>` scans an existing image; pass it together with `--sbom`. (ADR-0007)
- **Build a pinned upstream commit.** `source.git` in `nimpack.yaml` names a repository and commit to build
  instead of the project directory; `source.overlay` adds local files on top. git runs inside bubblewrap.
  `NIMBOPACKS_SOURCE_HOSTS` limits which hosts may be used, and `NIMBOPACKS_SOURCE_TOKEN` reads private
  repositories. Older releases ignore `source` with only a warning and build the project directory. (ADR-0006)
- **Multi-architecture images.** Set `image.archs` or pass `--arch x86_64,aarch64`. `--stage packages` and
  `--stage image` build each architecture on its own machine and combine the results. (ADR-0006)
- `update` scans every architecture and fails on the worst finding; `--sbom` can be repeated.

### Fixed

- A grype run that failed but still printed JSON without results was reported as "No CVEs found". It is now an
  error. A policy with `fail-on-severity` no longer makes `update` exit 2, and grype's own error is shown.

### Security

- **A project's grype policy can no longer touch the machine that runs the scan.** `.grype.yaml` and
  `update.grype_config` could make `update` overwrite any file you can write, or use another vulnerability
  database. Only settings that choose which findings count are now read from a policy inside the project; the
  rest are ignored with a warning. Pass a file outside the project with `--grype-config` to use them,
  or set them as `GRYPE_*` variables, for example `GRYPE_DB_AUTO_UPDATE=false`.
  `update.grype_config` and `vex-documents` must stay inside the project, and `.grype.toml` is not supported.
  (UPD-1, UPD-3)
- **Ctrl-C and SIGTERM clean up.** Stopping a private source fetch left the access token in the build cache.
  Run `rm -f ~/.nimbopacks/cache/builds/*/source-credential` if you have used one. (SRC-4)
- **Builds can no longer read the secrets in nimbopacks' environment.** melange, apko and grype inherited all
  of it, and code run by a build could read it from `/proc/1/environ` in the sandbox. They now get only the
  variables they need. Only the registry push still sees the rest. Anything a build read this way, such as a
  CI token, should be treated as exposed. `HTTP_AUTH`, for private APK repositories, is no longer passed
  either. (RUN-4)
- Go 1.26.12, which fixes three standard-library vulnerabilities govulncheck found reachable under 1.26.11
  (GO-2026-7049, GO-2026-7051, GO-2026-7052).
- `gosec` runs in the lint job through `.golangci.yaml`, and `task security` runs govulncheck and gosec
  locally on the Go version in `go.mod`. (CI-6)
- The CA bundle nimbopacks writes into the project directory is created `0600` and git-ignored; the copies
  installed in the image stay world-readable.
- A downloaded tool is written to a temporary file and renamed into place only after it verifies, so a
  failed or tampered download never leaves a binary behind.

## 0.2.2 — 2026-11-16

### Fixed

- **The container image publishes.** It has been missing since 0.2.0: the release job installed melange through
  an action that fails on current runners (`qemu-user-static` was renamed on Ubuntu 24.04; the fallback then
  died restarting `apparmor.service`), and underneath that, `apko.yaml` pinned versions Wolfi no longer carries
  (`apko~1.2.2-r1`, `melange~0.48.2-r1`, `grype~0.111.0-r2`). The job now installs both tools from upstream
  release archives with pinned SHA-256 digests, enables rootless bubblewrap with the sysctl this repo already
  uses elsewhere, and pins the image contents to versions that exist.
- A `vX.Y.Z-rc.N` tag no longer produces an image whose APK reports `0.0.0`. Prerelease tags map to apk's
  underscore form (`0.2.3-rc.1` becomes `0.2.3_rc1`); any tag shape that cannot be mapped fails the job instead
  of publishing a mislabelled artifact.
- The release job can be dry-run from a branch. `workflow_dispatch` builds the image without cutting a release,
  always under a run-scoped `ci-test-<run_id>` tag, so a manual run cannot reach `latest` or overwrite a release.

## 0.2.1 — 2026-11-15

### Fixed

- The container image publishes again. The release job failed while setting up melange, before any
  image work started: the setup action installs `qemu-user-static`, which Ubuntu 24.04 replaced with
  `qemu-user-binfmt`, so the step died with "no installation candidate". The job now runs on 22.04,
  which still has that package. Binaries, SBOMs and checksums were unaffected in 0.2.0; only the OCI
  image was missing.

## 0.2.0 — 2026-11-15

### Upgrading from 0.1.0

**Read this before upgrading.** No configuration that builds with 0.1.0 stops building, but several
fields changed meaning and the tool now tells you about problems it used to ignore.

- **Three `nimpack.yaml` fields are gone:** `build.context`, `update.auto_check` and
  `update.repositories`. None of them did anything — they were parsed and never read. A config that
  still sets them loads unchanged and produces an identical build plan; nothing needs editing.
- **`build.env` is now `build.options`.** The old key keeps working as a deprecated alias and prints a
  warning. If a config sets both, `options` wins. Rename at your convenience.
- **`image.ports` is reserved.** apko's image configuration has no exposed-ports input, so this field
  was accepted and then dropped on the floor. It is now reserved: setting it emits one warning per
  build and the value is not carried into the image. Use your orchestrator's service definition for
  ports; a container image has no say in what is published.
- **`image.labels` now reaches the image.** Labels are mapped onto apko annotations, so they appear in
  the image config where tools can read them.
- **The loader validates more and says more.** A missing or unreadable `schema_version` warns, an
  unrecognised key warns and names itself instead of being silently discarded, and `image.run_as: 0`
  warns because the container will run as root. These warn now and become errors with schema `"2"`.
- **`image.layering` is validated strictly, which is a departure from the above.** `strategy` must be
  `origin`, and `budget` is required, at least 1 and at most 126. Every config this rejects already
  failed inside apko, so the build was going to fail either way — it now fails earlier with the legal
  values named.

### Changed

- The Go toolchain is 1.26.11. The 1.24 line no longer receives security backports, and the standard
  library fixes for 26 reachable vulnerabilities live between go1.25.8 and go1.26.10.
- `govulncheck` now **fails the build** on a reachable vulnerability. It ran in report-only mode in
  0.1.0, which is the same as not running it.

### Fixed

- Building the `cve-patching` sample no longer fails. It pinned `openssl=3.0.7-r0`, a build Wolfi has
  since garbage-collected; the pin is removed and the sample still teaches pinning and remediation in
  its text.
- A pinned package no longer escapes the update check. Pinning recorded a version and then exempted it
  from the threshold, so a package pinned before a disclosure could stay silent about a critical
  vulnerability — the exact waiver the ADR warns against. A pin is metadata now, not an exemption.
- The apko layering default is documented correctly: no `layering` block produces a single layer.

### Security

- Every GitHub Action is pinned to a commit SHA.
- The release job no longer restores the Go module cache. It runs with write access to releases, so it
  is the reader that must not consume a cache an earlier pull-request run could have written.
- `step-security/harden-runner` runs in audit mode, and secret scanning covers the full history rather
  than the tip.

## 0.1.0 — 2026-07-05

First tagged release.
