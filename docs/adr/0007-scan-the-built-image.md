# 0007. Scan the built image as well as its SBOM

- **Status:** Accepted — 2027-01-02
- **Date:** 2027-01-01
- **Deciders:** Principal Architect (CLI, report format); Security Engineer (what the gate covers)
- **Affects:** `internal/update` (scan inputs, report, formatters); `types.PackageUpdate`; the
  `update` CLI (`--image`); which images fail `update --check`; the scanning sections of `README.md`
  and `CLAUDE.md`; threat model §9. Extends ADR-0006 B8. No change to `pkg/backend` or `nimpack.yaml`.

## Context

`update --check` scans the SBOM apko writes. That SBOM lists the APK packages in the image. The
application is one APK in it, and the libraries inside the application are not listed. So the gate
cannot see a vulnerable Go module, JAR, npm package or Python wheel.

This lets vulnerable images through. `traefik/whoami`, built on 2027-01-01, **passed**
`update --check` with "No CVEs found". The same image has one critical and six high findings in
`golang.org/x/net` and `google.golang.org/grpc`, all with a fix available.

Invariants that apply: CVE matching and suppression are grype's job, and nimbopacks has none of its
own. The exit codes are a public contract (`0` clean, `1` at or above `--fail-on`, `2` tool or
config error). Core packages do not switch on language.

### Measurements (2027-01-01)

Five upstream applications, x86_64, grype v0.122.0. "Image" is grype reading the image tarball.

| Image | SBOM scan | Image scan | Found by both | Only the image scan found |
|---|---|---|---|---|
| `whoami` (Go) | 0 | 7 | 0 | 7 Go modules |
| Fabric `peer` (Go) | 53 | 21 | 0 | 21 Go modules |
| `petclinic` (Java) | 66 | 29 | 0 | 26 JARs, 3 APK |
| `fastapi` (Python) | 93 | 13 | 0 | 13 APK (`python-3.12`, `sqlite-libs`) |
| Node sample (Node) | 55 | 45 | 0 | 45 APK (`nodejs-20`) |

- **M1. Neither scan contains the other.** They had no finding in common on any image.
- **M2. The image scan misses glibc.** It lists the glibc packages, but guesses the CPE
  `glibc-2.44:glibc-2.44`, which matches nothing. apko's SBOM declares the right one,
  `gnu:glibc:2.44`. Most of what it then matches are 2026 CVEs whose range includes 2.44; a few, such
  as CVE-2019-1010022, have no version range. Setting `add-cpes-if-none` did not help.
- **M3. grype cannot read our two-architecture tarball.** `docker-archive:` fails with "cannot process
  multiple docker manifests", with or without `--platform`. Copying one `manifest.json` entry and its
  blobs into a new tarball works, for amd64 and arm64.
- **M4. `oci-archive:` cannot read our tarballs at all**, even for one architecture. The existing
  fallback in `resolveScanInputs` uses it, so that fallback has never worked with an apko tarball.
- **M5. Cost.** An image scan took 5 to 18 s. The SBOM scan of the slowest one took 5 s.

## Decision

**1. Scan both, for every architecture.** After a build, `update` runs grype on each architecture's
SBOM and on that architecture's image. The matches are joined before `buildReport`. A scan that
fails makes the command exit `2`, and nothing is reported as clean from the other one.

**2. Split the tarball in `internal/update`.** For each `manifest.json` entry, write a temporary
tarball with that entry, its config and its layers, and scan it as `docker-archive:<path>`. A tarball
with one entry is scanned as it is. The architecture label comes from the image config, translated to
the APK name. Blobs are copied from tar to tar and never unpacked, so no name in the archive becomes
a path on the host. `manifest.json` and each config are limited to 1 MiB. Temporary files are
deleted after the scan. `ScanOCIArchive` is replaced by `ScanDockerArchive` (M4).

**3. Add `--image <tarball>`** to scan an existing image without building. It may be repeated, and
combined with `--sbom`. A staged build (ADR-0006 Part C) passes both:

```
nimbopacks update --check --image out/image.tar \
  --sbom out/sbom-x86_64.spdx.json --sbom out/sbom-aarch64.spdx.json
```

`--sbom` or `--image` alone still works, and prints a warning on stderr that says what was not
scanned: application libraries without `--image`, and system packages such as glibc without `--sbom`.

**4. Say what kind of package each finding is, and how to fix it.**

- `PackageUpdate` gains `type`, grype's package type (`apk`, `go-module`, `java-archive`, ...).
  Findings are grouped by type, name and version. Core code only asks whether it is `apk`, or empty,
  which grype returns for upstream projects that apko's SBOM lists beside its APKs, such as zlib.
  Those are reported as `apk`, so that a package both scans find is counted once.
- `PackageUpdate` gains `fixes`, the fix versions for each CVE. Today the report shows the first
  version of the first CVE: for Tomcat 11.0.27 that is 9.0.125, which is the wrong release line.
  `latest_version` is kept, and is set only when every CVE has the same single fix version.
- "Rebuild with the latest Wolfi packages" is printed only for `apk` findings. For the others the
  advice is to update the dependency in the application, or `source.git.commit` for upstream source.
- `update.pinned` names Wolfi packages, so it marks only `apk` findings.

**5. The new findings count towards `--fail-on` from the first release.** There is no opt-out flag.
Triage stays in `.grype.yaml`, which applies to both scans.

## Consequences

**Good:**

- The gate covers the application's own dependencies, which matters most when packaging someone
  else's source.
- It no longer depends on one matching method. The language runtimes that the SBOM scan missed
  (`nodejs-20`, `python-3.12`) are covered too.
- The tarball that is scanned is the one whose digest `--push` checks (ADR-0006 B6).
- No new tool: grype is already managed and pinned.

**Bad:**

- **Builds that pass today will fail.** `whoami` is one. The changelog must list this as breaking.
- Some findings cannot be fixed by the person building, because the library is pinned upstream.
  They need a newer upstream commit, an overlay or a `.grype.yaml` entry.
- Reports get longer, and the doubtful glibc matches (M2) stay.
- Each architecture takes 5 to 18 s more, and a multi-arch scan needs temporary disk space for a
  copy of each image.
- grype now parses files from the application's build, outside a sandbox. Before, it parsed only
  apko's JSON. This needs a threat model entry.
- `exclude` paths in `.grype.yaml` start to matter, so repository content gets another way to hide
  findings. This is the same accepted risk as `ignore` rules (threat model §9).
- It still cannot see everything. Statically linked C code and JavaScript bundled into one file
  carry no package metadata. "No CVEs found" must not be described as "no vulnerabilities".

**Neutral:**

- apko's SBOM does not change, so the SBOM we ship still omits application libraries. Fixing that is
  a separate decision.
- One vulnerability can appear under two IDs (`GO-…` and `GHSA-…`). The IDs are reported as grype
  gives them.

## Alternatives considered

**Scan only the image.** Simpler, and one scan per architecture. Rejected because of M2: it would
drop every glibc finding, and the gate would go quiet about the C library in almost every image.

**Keep scanning only the SBOM, and document the limit.** Rejected: `--check` is used as a merge gate,
and it reports "No CVEs found" for an image with a critical, fixable CVE.

**Add application libraries to the SBOM, then scan that.** This would fix the shipped SBOM as well,
and is the best long-term shape. Rejected for now: it needs syft as a fourth managed tool and a merge
of two SPDX documents, and the merged SBOM would differ from the one apko attaches to the image.

**Have each pack list its dependencies from its lockfile.** Rejected: a lockfile is not what ends up
in the image, custom build commands bypass it, and every pack would need its own parser.

**Scan the source directory** (`grype dir:`). Rejected: it reports development and test dependencies
that are not shipped, and misses what the build downloads.

**Push first and scan the registry reference**, which handles several architectures. Rejected: the
gate must run before an image is published.

**Unpack each image and scan the directory.** Rejected: it writes attacker-chosen paths and links to
the host, which the tar-to-tar copy avoids.

**Ship it as a warning first, or behind a flag.** Rejected: a gate that knows about a critical CVE and
exits `0` is the fault being fixed. Projects that need time can set `--fail-on` or use `.grype.yaml`.

## Verification

- Splitter tests: one and two entries, a missing blob, an oversized or malformed `manifest.json`,
  entry names containing `../`, and temporary files removed after success and failure.
- With grype faked: both scans run for every architecture; a failure in either exits `2`; a critical
  finding only in the image scan makes `--check` exit `1`, and so does one only in the SBOM scan.
- Report tests: the same name in two package types stays separate; each CVE keeps its own fix
  versions; the Wolfi advice appears only for `apk` findings; a pin does not mark a Go module.
- `--sbom` alone and `--image` alone each print their warning.
- **In CI, with real grype:** the `cve-gate` job builds an image holding the metadata of an npm package
  with a known critical CVE, and requires exit `1` for one architecture and for two, and exit `0` from
  the SBOM alone. This is the test that would have caught the problem, and it fails if a grype upgrade
  stops reading our tarballs. Metadata is enough for grype, and keeps vulnerable code out of this
  repository.
- Before acceptance, the Security Engineer reviews the threat model entry for grype parsing
  application files.
