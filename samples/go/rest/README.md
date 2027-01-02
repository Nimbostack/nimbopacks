# Go REST sample

A minimal HTTP service using the Go standard library — no third-party
dependencies, so the build is fast and the image is tiny.

## Build

```bash
nimbopacks build -o /tmp/go-rest-sample
```

## Run

```bash
docker load -i /tmp/go-rest-sample/image.tar
docker run --rm -p 8080:8080 go-rest-sample:latest-amd64
```

On an arm64 machine the name ends in `-arm64`.

## View

```bash
curl http://localhost:8080
curl -i http://localhost:8080/healthz
```
