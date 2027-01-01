# Contributing to Nimbopacks

## Architecture

```mermaid
flowchart LR
    cli["cmd/nimbopacks<br/>CLI"] --> pipeline["internal/pipeline<br/>orchestration"]
    cli --> update["internal/update<br/>CVE scanning"]
    cli --> toolchain["internal/toolchain<br/>pinned tools"]
    update --> pipeline
    pipeline --> config["internal/config<br/>loads and validates"]
    pipeline --> source["internal/source<br/>upstream fetch"]
    pipeline --> registry["internal/pack/registry"]
    pipeline --> stage["internal/stage<br/>split builds"]
    pipeline --> backend["pkg/backend/wolfi<br/>melange and apko"]
    packs["pkg/packs/*<br/>one per language"] -->|"register in init()"| registry
    cli --> templates["pkg/templates"]
```

Where things live:

```
nimbopacks/
├── cmd/
│   └── nimbopacks/          # CLI entry point (cobra)
├── internal/
│   ├── types/               # Shared types and nimpack.yaml schema
│   ├── pack/                # Pack interface + shared helpers
│   │   └── registry/        # Global pack registry (self-registration via init())
│   ├── cache/               # Build artifact cache
│   ├── config/              # nimpack.yaml loader
│   ├── pipeline/            # Orchestration: config → detect → plan → build
│   ├── source/              # Fetches source.git in a sandbox
│   ├── stage/               # Reads and writes --stage directories
│   ├── toolenv/             # Environment of external tools (no secrets)
│   ├── toolchain/           # Auto-download melange, apko, grype
│   ├── update/              # CVE scanning (grype invocation, SBOM resolution)
│   └── utils/               # Shared utilities (tlsutil)
├── pkg/
│   ├── backend/             # Build backend abstraction
│   │   └── wolfi/           # melange + apko backend
│   ├── packs/               # ← one directory per language
│   │   ├── dotnet/
│   │   ├── golang/
│   │   ├── java/
│   │   ├── node/
│   │   ├── python/
│   │   └── webserver/
│   └── templates/           # nimpack.yaml templates
│       └── templates/       # Standalone YAML files (go:embed)
```

**Key principle:** Detection generates config. Builds read config. No magic.

## Adding a New Language Pack

Touch 2 files:

1. Create `pkg/packs/<lang>/<lang>pack.go`
2. Add one blank import to `cmd/nimbopacks/main.go`

### The Pack Interface

```go
type Pack interface {
    Name() string
    Detect(ctx, srcDir) (*DetectResult, error)
    GenerateConfig(ctx, srcDir, detected, templateName) (*NimpackConfig, error)
    Plan(ctx, srcDir, cfg) (*BuildPlan, error)
}
```

**Detect** — Fast, read-only. Returns `SuggestedTemplate` to guide `nimbopacks init`.

**GenerateConfig** — Produces a `nimpack.yaml` from detection results. Called by `nimbopacks init --detect`.

**Plan** — Reads `nimpack.yaml`, produces melange + apko configs. This is the build path.

### Example

```go
package ruby

import (
    "context"
    "github.com/Nimbostack/nimbopacks/internal/pack"
    "github.com/Nimbostack/nimbopacks/internal/pack/registry"
    "github.com/Nimbostack/nimbopacks/internal/types"
)

func init() { registry.Register(&Pack{}) }

type Pack struct{}

func (p *Pack) Name() string { return "ruby" }

func (p *Pack) Detect(ctx context.Context, srcDir string) (*types.DetectResult, error) {
    if !pack.FileExists(srcDir, "Gemfile") {
        return nil, nil
    }
    return &types.DetectResult{
        PackName: "ruby", Confidence: 0.8,
        Summary: "Ruby project", SuggestedTemplate: "ruby-rails",
    }, nil
}

func (p *Pack) GenerateConfig(...) (*types.NimpackConfig, error) { ... }
func (p *Pack) Plan(...) (*types.BuildPlan, error) { ... }
```

Then in `cmd/nimbopacks/main.go`:

```go
_ "github.com/Nimbostack/nimbopacks/pkg/packs/ruby"
```

## Adding a New Template

Add a YAML file under `pkg/templates/templates/<pack>/`:

```yaml
# Template: ruby-rails
# Pack: ruby
# Description: Ruby on Rails application
# Tags: web, api
---
schema_version: "1"
project:
  name: {{ .ProjectName }}
...
```

The `go:embed` directive in `pkg/templates/` picks it up automatically at next build. No Go code changes needed.

## Design Principles

**Packs are self-contained.** All language-specific logic lives in `pkg/packs/<lang>/`. The core packages (`types`, `pipeline`, `backend`, `pack`) are language-agnostic — adding a new language should never require touching them. If you find you need a new top-level config field, open an issue first to discuss the schema change.

**Detect is fast and read-only.** `Detect()` must return quickly with no side effects — it runs on every `nimbopacks init --detect` call and is designed to be safe to run across many directories. No network calls, no shelling out, no writing files. Return `nil, nil` if the project doesn't match.

**Builds are config-driven.** Detection exists to generate `nimpack.yaml`. Builds always read it. This makes builds predictable and auditable — the config is the contract, not the detection result.

**Use the shared helpers.** `pack.FileExists`, `pack.ReadFile`, `pack.NewMelangeConfig`, `pack.NewApkoConfig`, and `pack.ApplyConfig` exist to keep pack code consistent. Prefer them over writing your own equivalents.

## Commit Messages

This project uses [Conventional Commits](https://www.conventionalcommits.org):

```
<type>(<scope>): <description>
```

Allowed types: `feat`, `fix`, `docs`, `chore`, `refactor`, `ci`, `test`, `perf`, `build`,
`revert`. The scope is the package or area you touched — `toolchain`, `config`, `update`,
`packs/golang`, `ci`.

```
feat: add ruby pack
fix(toolchain): handle missing melange binary
docs: update contributing guide
refactor(pipeline): simplify plan execution
```

The subject is imperative, lower case after the colon, no trailing full stop, and the whole
line fits in 72 characters. Put the reason in the body: what was wrong or missing, what the
change does about it, and the command you ran that shows it works. A reviewer should be able
to judge the change from the message alone.

### This repository is public

Do not cite anything a reader outside this repository cannot open: no keys from a private
issue tracker (`ABC-123`), no links into one, no local filesystem paths, no reviewer
names. The history is part of what people read, and a reference nobody can resolve is
noise. Describe the change instead.

### Co-authorship trailer

Commits produced by our automation end with:

```
Co-authored-by: Nimbostack Agentic Team <Nimbostack@users.noreply.github.com>
```

The hook adds this obligation only when the committer address is on a `nimbostack` domain
(or when `NP_AGENT_COMMIT=1` is set), so an outside contributor is never asked for it. A
human committing from our domains can skip it with `NP_HUMAN_COMMIT=1 git commit ...`.

### Enforce it locally

CI lints commits on every pull request, but the fast feedback is local:

```bash
task hooks          # installs scripts/commit-msg as .git/hooks/commit-msg
```

The hook rejects a subject over 72 characters, a non-conventional type, a trailing full
stop, a private tracker key or link, and a missing trailer on an automated commit. Do not
use `git commit --no-verify` to get past it; if the rule is wrong, change the hook in its
own commit.

## Running Tests

```bash
task test                                        # all tests
task test-verbose                                # all tests with verbose output
go test ./pkg/packs/dotnet/...                   # one pack
go test -v -run TestDetect_Solution ./...        # one test
task security                                    # govulncheck + gosec (task vuln / task gosec run one)
```

gosec must stay at zero issues. When a finding is a false positive, suppress that one line
with `// #nosec G304 -- why this is safe` rather than excluding the rule.

Pack tests create temp directories with `t.TempDir()` and write fixture files with a `writeFile` helper. See any existing pack test for the pattern.
