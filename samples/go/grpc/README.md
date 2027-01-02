# Go gRPC sample

A minimal gRPC server. To keep the sample readable and free of `protoc`
boilerplate, it registers two services that ship with `grpc-go` and need no
`.proto` generation:

- `grpc.health.v1.Health` — the standard gRPC health-check protocol
- `grpc.reflection.v1.ServerReflection` — exposes the schema at runtime

## Build

```bash
nimbopacks build -o /tmp/go-grpc-sample
```

## Run

```bash
docker load -i /tmp/go-grpc-sample/image.tar
docker run --rm -p 50051:50051 go-grpc-sample:latest-amd64
```

On an arm64 machine the name ends in `-arm64`.

## View

With [`grpcurl`](https://github.com/fullstorydev/grpcurl):

```bash
grpcurl -plaintext localhost:50051 list
grpcurl -plaintext localhost:50051 grpc.health.v1.Health/Check
```
