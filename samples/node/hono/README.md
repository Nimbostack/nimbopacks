# Node.js Hono sample

Minimal Hono HTTP API served by `@hono/node-server`. The build runs
`npm install --omit=dev` so only production dependencies land in the image.

There's no `package-lock.json` checked in, intentionally — the build will
generate one on first install. To pin lockfile-style, commit
`package-lock.json` and switch the build command to `npm ci --omit=dev`.

## Build

```bash
nimbopacks build -o /tmp/node-hono-sample
```

## Run

```bash
docker load -i /tmp/node-hono-sample/image.tar
docker run --rm -p 8080:8080 node-hono-sample:latest-amd64
```

On an arm64 machine the name ends in `-arm64`.

## View

```bash
curl http://localhost:8080
curl http://localhost:8080/healthz
```
