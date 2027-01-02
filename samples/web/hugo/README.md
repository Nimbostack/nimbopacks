# Web Hugo sample

A minimal Hugo site — one Markdown page (`content/_index.md`) and one HTML
layout (`layouts/index.html`), no theme. The build runs `hugo --minify`
which writes the rendered site to `public/`, and nginx serves it.

## Build

```bash
nimbopacks build -o /tmp/web-hugo-sample
```

## Run

```bash
docker load -i /tmp/web-hugo-sample/image.tar
docker run --rm -p 8080:8080 web-hugo-sample:latest-amd64
```

On an arm64 machine the name ends in `-arm64`.

## View

```bash
curl http://localhost:8080
```
