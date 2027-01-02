# Showcase: custom CA certificates

This sample walks through the **`tls`** section of `nimpack.yaml` —
injecting custom CA certificates into every layer of the build and into
the final image's trust store. The Go code is intentionally trivial.

## When you need this

Reach for `tls.ca_cert_paths` (or `tls.ca_dir_path`) when any of:

- You're behind a **corporate TLS-intercepting proxy** (Zscaler, Netskope,
  Palo Alto, BlueCoat, …) and APK/package fetches fail with
  `x509: certificate signed by unknown authority`.
- You pull packages from a **private Wolfi mirror** that uses a self-signed
  or internal-CA-signed certificate.
- Your application makes **outbound HTTPS calls to internal services** at
  runtime and needs to trust the same internal CAs.
- You push images to a **private registry** with a custom CA.

If `curl https://packages.wolfi.dev/os/...` works on your laptop but
`nimbopacks build` fails on TLS, this is almost certainly what's missing.

## The config

```yaml
tls:
  ca_cert_paths:
    - certs/example-ca.pem
```

That's the minimum. With that one field set, the listed CA(s) are:

1. Added to melange's environment when fetching APK packages.
2. Added to apko's environment when assembling the image.
3. **Baked into the final image's `/etc/ssl/certs/`** so the running
   application trusts them (unless `inject_into_image: false`).
4. Used by `nimbopacks build` itself when pushing to a registry.

## All TLS options

```yaml
tls:
  # 1. Explicit PEM file list, relative to the project root. Every path
  #    must resolve (symlinks included) to a file inside the project, and
  #    every file must hold only PEM certificates. Multiple files are
  #    concatenated in the order listed.
  ca_cert_paths:
    - certs/corporate-ca.pem

  # 2. Or: a directory of PEM files inside the project. All .pem and .crt
  #    files in the directory are loaded.
  ca_dir_path: certs/

  # 3. Whether to inject the CAs into the final image's trust store.
  #    Default: true. Set false if you only need the CAs during the build
  #    (e.g. to fetch deps) and don't want them in the published image.
  inject_into_image: true

```

You can combine `ca_cert_paths` and `ca_dir_path` — both are loaded.

A CA bundle that lives outside the project, such as one your company
installs at `/etc/ssl/internal/proxy-ca.pem`, goes on the command line
instead. nimpack.yaml may come from a repository you did not write, so it
cannot point the build at files elsewhere on your machine:

```bash
nimbopacks build --ca-cert /etc/ssl/internal/proxy-ca.pem
# or
NIMBOPACKS_CA_CERT=/etc/ssl/internal/proxy-ca.pem nimbopacks build
```

`tls.insecure: true` is rejected. Nimbopacks never disables TLS
verification; trust the CA instead.

## 1. Build the image

```bash
nimbopacks build -o /tmp/custom-ca-certs-sample
```

The included `certs/example-ca.pem` is a throwaway self-signed CA
generated for this sample. See [`certs/README.md`](certs/README.md) — in
your own project, replace it with your actual corporate CA and update the
path in `nimpack.yaml`.

## 2. Verify the CA was baked into the image

```bash
docker load -i /tmp/custom-ca-certs-sample/image.tar
docker create --name ca-check custom-ca-certs-sample:latest-amd64
docker cp ca-check:/etc/ssl/certs/nimbopacks-custom-ca.pem /tmp/ca-check.pem &&
  openssl x509 -in /tmp/ca-check.pem -noout -subject
docker rm ca-check
```

On an arm64 machine the name ends in `-arm64`.

The image has no shell, so this copies the file out instead of running a command inside. You should see
the subject of the example CA. With `inject_into_image: false`, `docker cp` fails because the file is not
there: the CA was used during the build but not shipped in the image.

## 3. Verify the running app trusts it

Mount a service that uses your CA and watch the call succeed:

```bash
# Inside the image, an outbound HTTPS call to a service signed by your
# internal CA should now succeed without -k / InsecureSkipVerify.
```

## Common pitfalls

- **Symptom**: build still fails with `x509: certificate signed by unknown
  authority` after setting `ca_cert_paths`.
  **Cause**: the PEM file isn't valid — wrong format, wrong encoding,
  empty, or it's a leaf cert rather than the CA cert.
  **Check**: `openssl x509 -in certs/your-ca.pem -noout -subject -issuer`
  should print the CA's own subject as both subject *and* issuer.

- **Symptom**: `nimbopacks build` works but the running app gets TLS
  errors when calling internal services.
  **Cause**: `inject_into_image: false` is set (or you set it once and
  forgot). Flip it to `true` (or remove it — `true` is the default).

- **Symptom**: works on Linux, fails inside the build runner on macOS/WSL.
  **Cause**: the docker runner (`--runner docker`) doesn't see your host
  trust store. Custom CAs must be declared in `nimpack.yaml` (files inside
  the project) or passed with `--ca-cert`; we don't read host trust stores
  implicitly (that would be both surprising and non-reproducible).

## Reference

- Schema: `internal/types/types.go` (`TLSConfig`)
- Implementation: `internal/utils/tlsutil.go`
