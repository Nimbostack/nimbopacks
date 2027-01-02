<div align="center">

# nimbopacks

**Turn source code into a minimal container image, with an SBOM and CVE scanning built in.**

[![CI](https://github.com/Nimbostack/nimbopacks/actions/workflows/ci.yml/badge.svg)](https://github.com/Nimbostack/nimbopacks/actions/workflows/ci.yml)
[![CodeQL](https://github.com/Nimbostack/nimbopacks/actions/workflows/codeql.yml/badge.svg)](https://github.com/Nimbostack/nimbopacks/actions/workflows/codeql.yml)
[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/Nimbostack/nimbopacks/badge)](https://scorecard.dev/viewer/?uri=github.com/Nimbostack/nimbopacks)
[![Go Report Card](https://goreportcard.com/badge/github.com/Nimbostack/nimbopacks)](https://goreportcard.com/report/github.com/Nimbostack/nimbopacks)
[![Go Version](https://img.shields.io/github/go-mod/go-version/Nimbostack/nimbopacks)](go.mod)
[![License](https://img.shields.io/badge/license-Apache%202.0-blue.svg)](LICENSE)

[Quick start](#quick-start) · [How it works](#how-it-works) · [CVE scanning](#cve-scanning) · [Security](#security) · [Commands](#command-reference) · [Samples](samples/README.md)

</div>

Nimbopacks builds container images without a Dockerfile. You describe the application in one file,
`nimpack.yaml`, or let nimbopacks generate it from your project. It then builds the image from
[Wolfi](https://github.com/wolfi-dev) packages using [melange](https://github.com/chainguard-dev/melange)
and [apko](https://github.com/chainguard-dev/apko).

- **Small images.** They hold your application and the packages it needs, and run as a non-root user by default.
- **An SBOM with every build,** one for each architecture.
- **CVE scanning in the same tool,** for system packages and for the libraries inside your application.
- **Six stacks:** .NET, Go, Java, Node.js, Python and static web sites, each with [working samples](samples/README.md).
- **Isolated builds.** Build commands run in a [bubblewrap](https://github.com/containers/bubblewrap) sandbox
  that cannot see your home directory or nimbopacks' environment variables.

> **Status:** pre-1.0. The configuration can still change between minor versions; see the
> [changelog](CHANGELOG.md) before you upgrade.

## Quick start

You need Linux with bubblewrap (`apt install bubblewrap` or `dnf install bubblewrap`). See
[Requirements](#requirements) for macOS, WSL2 and Ubuntu 24.04.

```bash
# 1. Install nimbopacks, then its build tools (pinned versions, checked by SHA-256)
go install github.com/Nimbostack/nimbopacks/cmd/nimbopacks@latest
nimbopacks toolchain install

# 2. Generate nimpack.yaml from your project
cd my-app
nimbopacks init --detect

# 3. Build, load and run
nimbopacks build --tag my-app:dev -o ../my-app-image
docker load -i ../my-app-image/image.tar             # adds the architecture to the name
docker run --rm -p 8080:8080 my-app:dev-amd64        # my-app:dev-arm64 on an arm64 machine

# 4. Scan for CVEs
nimbopacks update --check
```

Keep the output directory outside your project, or the next build can copy the old image into the new one.

No project at hand? Build a sample: `cd samples/go/rest && nimbopacks build`.

## How it works

```mermaid
flowchart LR
    src["Your source code"] -->|"init --detect"| cfg["nimpack.yaml"]
    tpl["Template"] -->|"init"| cfg

    subgraph build ["nimbopacks build"]
        direction LR
        pack["Language pack<br/>plans the build"] --> melange["melange<br/>compiles in a sandbox"]
        melange -->|"APK package"| apko["apko<br/>assembles the image"]
    end

    cfg --> pack
    wolfi[("Wolfi packages")] --> melange
    wolfi --> apko
    apko --> image["OCI image"]
    apko --> sbom["SBOM"]
    image --> grype["grype<br/>scans for CVEs"]
    sbom --> grype
```

**`nimpack.yaml` is the single source of truth.** Detection only writes that file, and builds only read it, so
the file always tells you what will be built. A small one looks like this:

```yaml
schema_version: "1"
project:
  name: my-app
  version: 1.0.0
build:
  pack: golang
image:
  entrypoint: /usr/bin/my-app
  packages:
    - ca-certificates-bundle
```

Builds are not byte-for-byte reproducible: building the same thing twice gives the same application but a
different image digest. Each build signs its packages with a new key and records its own work directory, and
both end up in the image. [ADR-0003](docs/adr/0003-dead-field-disposition.md) explains why the key is not reused.

## Templates

`nimbopacks init <template>` writes a starting `nimpack.yaml`. `nimbopacks templates` lists them:

<details>
<summary>All templates</summary>

```
  dotnet:
    dotnet-blazor         .NET Blazor Web App (interactive server rendering)
    dotnet-grpc           .NET gRPC service (ASP.NET Core, HTTP/2)
    dotnet-minimal-api    .NET Minimal API (single file, lightweight)
    dotnet-solution       .NET Solution monorepo (multiple projects)
    dotnet-webapi         .NET Web API (single project)
    dotnet-worker         .NET Worker Service (background service, no HTTP port)
  go:
    go                    Go REST API (gin, echo, chi, or stdlib)
    go-grpc               Go gRPC service with protobuf
  java:
    java-gradle           Java Gradle application
    java-maven            Java Maven application
    java-micronaut        Micronaut 4 application (Maven, shaded jar)
    java-quarkus          Quarkus 3 application (Maven, uber-jar)
    java-webflux          Spring Boot WebFlux reactive app (Maven, Netty)
  node:
    node-express          Node.js Express API
    node-fastify          Node.js Fastify API
    node-hono             Node.js Hono API
    node-nestjs           NestJS application compiled with tsc
    node-nextjs           Next.js application with standalone output
  python:
    python-django         Python Django with gunicorn
    python-fastapi        Python FastAPI with uvicorn
  web:
    web-hugo              Hugo static site
    web-spa               SPA (React/Vue/Svelte/Angular) with nginx
    web-static            Plain static HTML site with nginx
```

</details>

Each template has a working application in [`samples/`](samples/README.md).

## Pushing images

`--push` sends the image to the registry in `--tag`, using your `docker login` credentials:

```bash
nimbopacks build --tag ghcr.io/myorg/myapp:v1.2.3 --push

# A registry with a private certificate authority
nimbopacks build --tag registry.internal/myapp:v1.0.0 --push --ca-cert /path/to/ca.pem
```

To scan the image before it leaves your machine or pipeline, build it, scan it, then push the same file (after
v0.3.0):

```bash
nimbopacks build -o ../my-app-image
nimbopacks update --check --image ../my-app-image/image.tar --sbom ../my-app-image/sbom-x86_64.spdx.json
nimbopacks push --image ../my-app-image/image.tar --tag ghcr.io/myorg/myapp:v1.2.3
```

On an arm64 machine the SBOM is `sbom-aarch64.spdx.json`; the build prints its name.

`push` assembles nothing, so the registry gets exactly the image you scanned. It checks the file first and sends
nothing if it is damaged. If the file passes through storage others can write to, add `--digest` with the digest
that `build` printed, and any other image is refused. See [ADR-0008](docs/adr/0008-push-the-built-archive.md).

`--push` always needs `--tag`, so a `nimpack.yaml` can never choose where your image goes. Without `--tag`, a
local build is tagged `<project-name>:latest`.

## CVE scanning

`nimbopacks update` builds the image and scans it with [grype](https://github.com/anchore/grype). It scans the
SBOM for system packages and the image for the libraries inside your application, because each finds what the
other misses.

```mermaid
flowchart LR
    scan["nimbopacks<br/>update --check"] --> q{"CVE at or above<br/>--fail-on?"}
    q -->|"No"| ok["Exit 0<br/>ship it"]
    q -->|"Yes"| fail["Exit 1<br/>CI stops"]
    fail -->|"System package"| rebuild["Rebuild to get<br/>the fix from Wolfi"]
    fail -->|"Application library"| deps["Update your<br/>dependency"]
    fail -->|"Does not affect you"| triage["Record it in<br/>.grype.yaml"]
```

```bash
nimbopacks update                               # report only, always exits 0 after a scan
nimbopacks update --check                       # fail on high and critical
nimbopacks update --check --fail-on critical    # fail on critical only
nimbopacks update --check --format sarif -o results.sarif    # for GitHub Code Scanning

# Scan an existing build. Pass both; repeat --sbom for each architecture (sbom-aarch64.spdx.json on arm64).
nimbopacks update --check --image ../my-app-image/image.tar --sbom ../my-app-image/sbom-x86_64.spdx.json
```

| Exit code | Meaning |
|---|---|
| `0` | No CVE at or above the threshold |
| `1` | At least one CVE at or above the threshold (`--check` only) |
| `2` | The scan or the configuration failed |

**What a clean result means:** grype recognized no vulnerable package. Statically linked C code and JavaScript
bundled into one file carry no package information, so they cannot be checked.

**Triage.** A `.grype.yaml` in the project root is used automatically. It may only choose which findings count,
for example with `ignore`, `exclude` or `vex-documents`; other grype settings in it are ignored with a warning.
Put those in your own file outside the project and pass it with `--grype-config`.

| Variable | Use |
|---|---|
| `NIMBOPACKS_FAIL_ON` | Default for `--fail-on` |
| `NIMBOPACKS_FORMAT` | Default for `--format` |
| `NIMBOPACKS_GRYPE_CONFIG` | Default for `--grype-config` |
| `NIMBOPACKS_GRYPE_DB_CACHE` | Directory for grype's database, to cache it in CI |

## Multi-architecture images

```yaml
image:
  archs: [x86_64, aarch64]   # default: the architecture of the build machine
```

`nimbopacks build` then puts both in one image. The foreign architecture runs under emulation
(`qemu-user-static`), which is slow for large projects. To avoid that, build each on its own machine:

```mermaid
flowchart LR
    cfg["Same nimpack.yaml<br/>and source"] --> a["x86_64 machine<br/>--stage packages"]
    cfg --> b["arm64 machine<br/>--stage packages"]
    a -->|"stage-x86_64"| m["Any machine<br/>--stage image"]
    b -->|"stage-aarch64"| m
    m --> r["One image,<br/>both architectures"]
```

```bash
nimbopacks build --stage packages --arch x86_64  -o stage-x86_64     # on x86_64
nimbopacks build --stage packages --arch aarch64 -o stage-aarch64    # on arm64
nimbopacks build --stage image --from stage-x86_64 --from stage-aarch64 \
  --tag ghcr.io/myorg/myapp:v1.2.3 --push
```

Every command needs the same configuration and source files, and nimbopacks refuses stages that differ. Files
generated in the project directory between the commands count too. It cannot tell whether someone replaced the
packages themselves, so move stage directories only through storage you trust.

## Building upstream source

To package a project that lives in another repository, pin its commit:

```yaml
source:
  git:
    url: https://github.com/hyperledger/fabric
    commit: 1a81040fedf764d63b75361fb1858e730e17074a  # required; decides what is built
    ref: v2.5.10                                      # optional; fails if the tag has moved
  overlay: overlay/                                   # optional; local files copied on top
```

```mermaid
sequenceDiagram
    participant N as nimbopacks
    participant S as git in a sandbox
    participant H as Git host
    participant B as Build

    N->>N: Check the URL and the allowed hosts
    N->>S: Fetch this commit
    S->>H: HTTPS only, no redirects
    H-->>S: Source at the pinned commit
    S-->>N: Checkout
    N->>N: Refuse links that leave the tree, remove .git
    N->>N: Copy the overlay on top
    N->>B: Build as usual
```

Build commands can read `$NIMBOPACKS_SOURCE_COMMIT`, `$NIMBOPACKS_SOURCE_URL` and `$NIMBOPACKS_SOURCE_REF`.

| Variable | Use |
|---|---|
| `NIMBOPACKS_SOURCE_HOSTS` | Comma-separated hosts that may be fetched from. Set it in any CI that builds pull requests. |
| `NIMBOPACKS_SOURCE_TOKEN` | Token for a private repository. Sent only to the hosts above, and not visible to the build. |
| `NIMBOPACKS_SOURCE_USER` | User name for the token (default `x-access-token`) |

## Monorepos

For .NET solutions, or any multi-project setup:

```yaml
# nimpack.yaml
artifacts:
  - name: api
    source: src/MyApp.Api
    command: "dotnet publish src/MyApp.Api -c Release -o /home/build/output/app/api"
    dest: /app/api
  - name: worker
    source: src/MyApp.Worker
    command: "dotnet publish src/MyApp.Worker -c Release -o /home/build/output/app/worker"
    dest: /app/worker
```

## Security

A `nimpack.yaml` can come from someone you do not trust, such as the author of a pull request. This is what
stands between it and your machine:

```mermaid
flowchart LR
    subgraph untrusted ["Untrusted: comes with the repository"]
        cfg["nimpack.yaml"]
        code["Source and<br/>dependencies"]
        policy[".grype.yaml"]
    end

    subgraph guard ["What nimbopacks does with it"]
        check["Validates it and keeps<br/>paths inside the project"]
        sandbox["Runs build commands in a<br/>sandbox without your files"]
        triage["Reads triage<br/>settings only"]
    end

    subgraph trusted ["What stays under your control"]
        target["Where the image is pushed<br/>(only --tag)"]
        secrets["Your secrets and<br/>home directory"]
        files["Files outside<br/>the project"]
    end

    cfg --> check
    code --> sandbox
    policy --> triage
    check -.-x|"cannot choose"| target
    sandbox -.-x|"cannot read"| secrets
    triage -.-x|"cannot write"| files
```

**What it does not protect against**

- **Network access.** Build commands can reach the internet, your local network and services on `localhost`,
  because dependencies must be downloaded. Build untrusted code on a machine that cannot reach anything private.
- **`--runner docker`.** It runs builds under the host's Docker daemon, which is a weaker boundary.
- **The code itself.** A malicious dependency ends up in your image like any other. Scanning finds known
  vulnerabilities, not backdoors.

**When building untrusted pull requests:** use a fresh, isolated runner, set `NIMBOPACKS_SOURCE_HOSTS`, and do
not set a source token or log in to a registry there.

The [threat model](docs/security/threat-model.md) lists every known risk, including the open ones. Please report
vulnerabilities privately, as [SECURITY.md](SECURITY.md) describes.

## Using it in CI

```yaml
jobs:
  image:
    runs-on: ubuntu-latest
    permissions:
      contents: read
      packages: write
      security-events: write
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with:
          go-version: stable
      - name: Install nimbopacks
        run: |
          sudo apt-get update && sudo apt-get install -y bubblewrap
          # Ubuntu 24.04 blocks the user namespaces that bubblewrap needs.
          sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0
          go install github.com/Nimbostack/nimbopacks/cmd/nimbopacks@latest
          nimbopacks toolchain install
      - name: Scan
        run: nimbopacks update --check --format sarif -o results.sarif
      - uses: github/codeql-action/upload-sarif@v3
        if: always() && hashFiles('results.sarif') != ''
        with:
          sarif_file: results.sarif
      - name: Build and push
        run: |
          echo "${{ github.token }}" | docker login ghcr.io -u "${{ github.actor }}" --password-stdin
          nimbopacks build --tag "ghcr.io/myorg/myapp:${{ github.sha }}" --push
```

For real pipelines, pin nimbopacks to a version and the actions to commit hashes.

### Container image

Each release also publishes an image with nimbopacks and its tools:

```bash
docker run --rm --privileged -v "$PWD:/src" -w /src ghcr.io/nimbostack/nimbopacks:latest build
```

It needs `--privileged`, because containers normally may not create the sandbox that builds run in. That gives
the container full control of the host, so do not use it for code you do not trust. Verify its signature first:

```bash
cosign verify ghcr.io/nimbostack/nimbopacks:latest \
  --certificate-identity-regexp="^https://github.com/Nimbostack/nimbopacks/.github/workflows/release.yml@" \
  --certificate-oidc-issuer="https://token.actions.githubusercontent.com"
```

## Command reference

| Command | Description |
|---|---|
| `nimbopacks init <template>` | Scaffold `nimpack.yaml` from a template |
| `nimbopacks init --detect` | Auto-detect project type and generate config |
| `nimbopacks detect` | Detect project type (read-only, no files written) |
| `nimbopacks detect --generate` | Detect and write `nimpack.yaml` |
| `nimbopacks build` | Build OCI image from `nimpack.yaml` |
| `nimbopacks build --tag <ref> --push` | Build and push to a registry |
| `nimbopacks push --image <file> --tag <ref>` | Push an image built earlier, unchanged |
| `nimbopacks build --arch <list>` | Build for `x86_64`, `aarch64` or both |
| `nimbopacks update` | Scan for CVEs, print remediation (non-blocking) |
| `nimbopacks update --check` | Scan for CVEs, exit 1 if found at threshold |
| `nimbopacks templates` | List available templates |
| `nimbopacks packs` | List registered language packs |
| `nimbopacks status` | Show toolchain, backends, and packs |
| `nimbopacks toolchain install` | Download melange, apko, grype at the pinned versions, verified by SHA-256 |
| `nimbopacks toolchain status` | Show installed versions |
| `nimbopacks toolchain upgrade` | Move to the versions this release pins |
| `nimbopacks toolchain remove` | Remove managed toolchain |
| `nimbopacks version` | Print version |

Run any command with `--help` for its flags.

## Requirements

| System | Setup |
|---|---|
| Linux | Install bubblewrap |
| Ubuntu 24.04 | Also allow user namespaces: `sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0` |
| macOS, or WSL2 without bubblewrap | Use `--runner docker`, which isolates builds less |
| Building for another architecture | Install `qemu-user-static` |

**"Disk quota exceeded" or "no space left"?** melange unpacks its build environment in the temporary directory.
Set `TMPDIR` to a directory on a larger disk.

## Contributing

Contributions are welcome. A new template is one YAML file, and a new language pack is one Go file plus an
import. Start with [CONTRIBUTING.md](CONTRIBUTING.md); design decisions are in [`docs/adr`](docs/adr/README.md).

## Acknowledgements

Nimbopacks builds on top of excellent open source tools:

- **[melange](https://github.com/chainguard-dev/melange)** — APK package builder from source, by [Chainguard](https://chainguard.dev)
- **[apko](https://github.com/chainguard-dev/apko)** — OCI image assembler from APK packages, by [Chainguard](https://chainguard.dev)
- **[grype](https://github.com/anchore/grype)** — vulnerability scanner for container images and SBOMs, by [Anchore](https://anchore.com)
- **[Wolfi](https://github.com/wolfi-dev/os)** — supply chain-hardened Linux undistro, by [Chainguard](https://chainguard.dev)

## License

[Apache License 2.0](LICENSE)
