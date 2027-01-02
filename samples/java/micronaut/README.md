# Java Micronaut sample

Minimal Micronaut 4 app (Netty HTTP server) built with Maven on JDK 21.

## Jar packaging

The Micronaut Maven plugin's `package` goal builds a single executable shaded
("fat") jar at `target/<finalName>.jar`. This sample sets `<finalName>app</finalName>`
in `pom.xml`, so the runnable jar is `target/app.jar` and the image cmd is the
standard `["-jar", "/app/app.jar"]`.

## Build

```bash
nimbopacks build -o /tmp/java-micronaut-sample
```

## Run

```bash
docker load -i /tmp/java-micronaut-sample/image.tar
docker run --rm -p 8080:8080 java-micronaut-sample:latest-amd64
```

On an arm64 machine the name ends in `-arm64`.

## View

```bash
curl http://localhost:8080
curl http://localhost:8080/healthz
```
