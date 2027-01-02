# 0008. Push the archive that was built and scanned

- **Status:** Accepted — 2027-01-02
- **Date:** 2027-01-02
- **Deciders:** Principal Architect (CLI, dependency); Security Engineer (credentials, REG-1)
- **Affects:** new command `nimbopacks push`; `build --push`; new package `internal/push`; `pkg/backend/wolfi`;
  `internal/toolenv`; `go.mod`; threat model RUN-4 and REG-1. Replaces ADR-0006 B6. No change to
  `nimpack.yaml` or to the `backend.Backend` interface.

## Context

A pipeline should build, scan, then push, and only the push step should hold the registry login. Nimbopacks
could not push an image it had built earlier. The push step had to run `build --stage image --push`, which
assembles the image again and looks up the Wolfi packages again. In a Tekton run the scanned image and the
pushed image had different digests. If Wolfi publishes a package between the two steps, the registry gets an
image that nobody scanned.

`build --push` had a smaller form of this problem. It ran `apko build`, then `apko publish`, and compared the
digests (ADR-0006 B6). On a mismatch the build failed, but the tag had already moved.

apko cannot push an existing archive: `apko publish` always assembles.

## Decision

**1. Add `nimbopacks push --image <image.tar> --tag <ref> [--digest <sha256>]
[--ca-cert <pem>]`.** It reads no `nimpack.yaml` and
runs no managed tool. `--tag` is required, for the reason in ADR-0006 B7. `--digest` takes the digest
that `build` prints and refuses any other image.

**2. Send the bytes in the archive.** Manifests are uploaded as stored, never parsed and written again, so the
registry's digest is `sha256(index.json)` of the archive.

**3. Check the whole archive before sending anything.** Every manifest, config and layer must match its digest.
`manifest.json`, which the CVE scan reads, must describe the same images as `index.json`, which the push
sends. Only plain files that belong to the image are accepted: no duplicate names, links, extra files or extended
tar headers. A sparse entry, for example, reads differently through a tar reader than it is stored. Otherwise an
altered archive could be scanned as one image and pushed as another.

**4. Move the tag last.** Blobs go first, then image manifests, then the index under the tag. A push that fails
leaves the tag where it was.

**5. `build --push` uses the same code** on the archive it just wrote. The image is assembled once, and the
digest comparison in B6 is no longer needed.

**6. Use `github.com/google/go-containerregistry`,** the library apko pushes with. Logins work as before: the
Docker config, its credential helpers, and `GITHUB_TOKEN` for ghcr.io.

**7. Never send a login over plain HTTP to another machine.** For a private address, the library falls back to
HTTP when HTTPS fails or is slow, so someone on the network who blocks HTTPS could collect the login. apko does
this too. A registry without HTTPS still works without a login, or on the same machine.

## Consequences

**Good:**

- The image in the file you scanned is the image that is pushed.
- The push step needs no source, no stage directory and no toolchain, so less runs next to the registry login.
- melange, apko and grype never receive the registry credentials. Only credential helpers do.

**Bad:**

- One direct dependency and its indirect ones, in code that handles credentials. The binary grows by about 12%
  and holds 13 modules instead of 4.
- The archive is read twice, once to check it and once to send it.
- **A registry that needs a login and offers only HTTP no longer works** from another machine. There is no
  override.
- Credential helpers inherit the environment of nimbopacks. The source token is removed from it first.

**What this does not do:**

- It cannot tell that the file was replaced by another valid image after the scan, unless `--digest` is given and
  the digest travels apart from the file, for example as a pipeline output.
- It does not require a scan. The pipeline has to put the scan first.
- It uploads no SBOM and signs nothing, so whoever pulls the image can check neither.

## Alternatives considered

- **Lock the package versions between the two steps** (`apko lock`). The image would still be assembled twice,
  and the push step would still need the stage directory and the toolchain.
- **Manage `crane` or `skopeo` as a fourth tool.** That is one more binary to pin and verify, and it would not
  compare `manifest.json` with `index.json`.
- **Write the registry protocol ourselves.** Token exchange, credential helpers and retries are easy to get
  wrong, and mistakes there leak credentials.
- **Keep `apko publish` for `build --push`.** Two ways to push, one of which can move the tag to an unchecked
  image.

## Verification

- `internal/push`: every byte arrives unchanged in an in-memory registry; each kind of altered archive is
  refused with no write sent; a refused manifest leaves the tag alone;
  another digest than the one asked for is refused.
- `TestAssembleImage_Push`: `build --push` assembles once and pushes that file.
- `TestTools_DoNotReceiveSecrets`: no managed tool receives registry credentials.
