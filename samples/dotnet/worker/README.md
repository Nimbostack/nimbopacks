# .NET Worker Service sample

A .NET 8 Worker Service (`Microsoft.NET.Sdk.Worker`) running a single
`BackgroundService` that logs a heartbeat every 5 seconds. It is not a web
app, so it exposes no ports and only needs the base .NET runtime (no ASP.NET
runtime).

## Build

```bash
nimbopacks build -o /tmp/dotnet-worker-sample
```

## Run

```bash
docker load -i /tmp/dotnet-worker-sample/image.tar
docker run --rm --name worker-sample dotnet-worker-sample:latest-amd64
```

On an arm64 machine the name ends in `-arm64`.

## View

The worker logs to stdout. Tail the logs:

```bash
docker logs -f worker-sample
```
