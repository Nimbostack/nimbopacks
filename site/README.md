# The nimbopacks site

Source of <https://nimbostack.github.io/nimbopacks/>. `.github/workflows/pages.yml` publishes it from `main`.

```bash
task site                                        # writes dist/site
python3 -m http.server -d dist/site 8000         # then open http://localhost:8000
go test ./site                                   # links, anchors and example files
```

| Path | Contents |
|---|---|
| `pages/` | One HTML body per page. Add a new page to `pages` in `build.go` as well. |
| `layout.html`, `static/` | What every page shares. The look follows the Nimbostack site. Fonts are served from here, so visitors contact no third party. |
| `examples/` | Files shown on the pages. Those in `nimpack/` must pass nimbopacks' own validation. |
| `diagrams/` | Drawings in the Nimbostack palette. `src/` has the definitions they were drawn from with Archify; the last `<style>` in each SVG sets the colors. |

In a page, `{{file "samples/go/rest/nimpack.yaml"}}` shows a file of this repository and `{{repo "docs/adr"}}` links to
one. The build fails if it does not exist.

**Write with technical confidence.** State limits as engineering facts, without hedging or apology, and never leave out one
that affects security.

**Say only what the code does.** Check a claim against the code, not against other documentation. Numbers on the home
and CVE scanning pages come from the same real builds and carry their date; measure all of them again when you change one.

**For each release,** change `release` in `build.go` and the version in `examples/` and `pages/`, and run the pipelines
again before you keep the "Verified with" notes on the CI page.
