# .NET solution (monorepo) sample

A real `.sln` with two projects packaged into **one image**:

- **`MyApp.Api`** — ASP.NET Core minimal API, listens on `:8080`.
- **`MyApp.Worker`** — `IHostedService` background worker that logs a
  heartbeat every 10 seconds.

This is the canonical nimbopacks **monorepo** pattern:
`build.command` restores the solution once, then each entry in `artifacts:`
runs its own `dotnet publish` and lands in `/app/<name>` inside the image.

## Layout

```
dotnet/monorepo/
├── MyApp.sln
├── nimpack.yaml
└── src/
    ├── MyApp.Api/
    │   ├── MyApp.Api.csproj
    │   ├── Program.cs
    │   └── appsettings.json
    └── MyApp.Worker/
        ├── MyApp.Worker.csproj
        ├── Program.cs
        ├── Heartbeat.cs
        └── appsettings.json
```

## Build

```bash
nimbopacks build -o /tmp/dotnet-solution-sample
```

## Run

The default entrypoint runs the API:

```bash
docker load -i /tmp/dotnet-solution-sample/image.tar
docker run --rm -p 8080:8080 dotnet-solution-sample:latest-amd64
curl http://localhost:8080
curl http://localhost:8080/healthz
```

On an arm64 machine the name ends in `-arm64`.

To run the worker out of the same image, override the argument (the entrypoint is already `dotnet`):

```bash
docker run --rm dotnet-solution-sample:latest-amd64 /app/worker/MyApp.Worker.dll
```

## Adding more projects

Add a new directory under `src/`, register it in `MyApp.sln`, and add a new
entry to `artifacts:` in `nimpack.yaml`. No other files need to change.
