# Web static sample

A single `index.html` served by nginx — no build step.

## Build

```bash
nimbopacks build -o /tmp/web-static-sample
```

## Run

```bash
docker load -i /tmp/web-static-sample/image.tar
docker run --rm -p 8080:8080 web-static-sample:latest-amd64
```

On an arm64 machine the name ends in `-arm64`.

## View

```bash
curl http://localhost:8080
```

Or open http://localhost:8080 in a browser.
