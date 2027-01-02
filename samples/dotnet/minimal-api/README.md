# .NET minimal API sample

A single-file ASP.NET Core minimal API on .NET 8.

## Build

```bash
nimbopacks build -o /tmp/dotnet-minimal-api-sample
```

## Run

```bash
docker load -i /tmp/dotnet-minimal-api-sample/image.tar
docker run --rm -p 8080:8080 dotnet-minimal-api-sample:latest-amd64
```

On an arm64 machine the name ends in `-arm64`.

## View

```bash
curl http://localhost:8080
curl http://localhost:8080/healthz
```
