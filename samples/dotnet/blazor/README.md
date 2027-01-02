# .NET Blazor sample

A minimal .NET 8 Blazor Web App using interactive server-side rendering
(Blazor Server). It serves a single `Home` page with an interactive counter.
Listens on port 8080.

## Build

```bash
nimbopacks build -o /tmp/dotnet-blazor-sample
```

## Run

```bash
docker load -i /tmp/dotnet-blazor-sample/image.tar
docker run --rm -p 8080:8080 dotnet-blazor-sample:latest-amd64
```

On an arm64 machine the name ends in `-arm64`.

## View

Open the app in a browser:

```bash
curl http://localhost:8080/
# or visit http://localhost:8080/ and click the counter button
```
