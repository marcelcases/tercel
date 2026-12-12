# Agent binary size analysis

## Scope

This document records size-reduction options for the `v0.1.0` Linux agent binaries. It is an analysis only; the normal release build remains unchanged.

## Current build

`Dockerfile.dev` builds with:

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=<arch> \
  go build -trimpath \
  -ldflags="-s -w -X main.version=<version>" \
  -o /out/tercel ./cmd/tercel
```

The binaries are statically linked and stripped. `-s -w` already removes the normal symbol and DWARF data. The current `v0.1.0` sizes are:

| Variant | amd64 | arm64 |
| --- | ---: | ---: |
| Current raw binary | 10,731,704 B | 10,027,192 B |
| `-buildid=` additionally | 10,731,668 B | negligible difference |
| `-gcflags=all=-l` | 9,986,232 B | 9,175,224 B |
| `gzip -9` payload | 4,331,690 B | 3,913,833 B |
| `xz -9e` payload | 3,357,996 B | 2,854,188 B |
| UPX `--best --lzma` | 3,365,976 B | 2,764,828 B |
| `-gcflags=all=-l` + UPX | 2,729,716 B | 2,362,296 B |

The compressed payload values are archive/download sizes. They do not reduce the installed executable size unless the packed executable itself is used.

## Where the size goes

The amd64 ELF sections are approximately:

- `.text`: 4.82 MiB
- `.rodata`: 1.99 MiB
- `.gopclntab`: 3.03 MiB
- Other file-backed data and metadata: approximately 0.4 MiB

`.gopclntab` is Go runtime metadata used for stack traces and runtime function lookup. It should not be removed with post-link hacks. The binary also includes the Pion WebRTC dependency closure: ICE, DTLS, SCTP, SRTP, SDP, RTP, crypto, and related runtime code. Tercel uses only WebRTC DataChannels, but Pion's general WebRTC API includes media codec paths.

The application-specific code and `creack/pty` are small. Replacing those dependencies will not produce a meaningful reduction.

## Options

### Compressed release assets

Publish `.gz` or `.xz` assets and decompress them in the installer.

- Safest option.
- No runtime or protocol change.
- Reduces download bandwidth substantially.
- Leaves the installed raw binary at approximately 10 MB.
- `gzip` is more universally available; `xz` is smaller but less universal.

### UPX

UPX 5.2.0 produced approximately 3.37/2.76 MB with `--best --lzma`. Both amd64 and arm64 packed files passed `upx -t`; amd64 also executed `--version` successfully.

Advantages:

- Large reduction in the installed file size.
- No application source changes.
- Compatible with the current checksum-and-replace installer model.

Risks:

- The executable self-unpacks at startup; runtime memory is not reduced.
- Startup and process behavior require measurement.
- Packed binaries may be flagged by antivirus or security tooling.
- CI must pin and checksum the UPX tool and generate checksums after packing.
- Both architectures require systemd, upgrade/rollback, direct WebRTC, TURN, and failure-path validation.

### Disable inlining

`-gcflags=all=-l` reduced the raw binary by approximately 7% on amd64 and 8.5% on arm64. `go test -gcflags=all=-l ./...` passed.

This disables inlining across the standard library, Pion, and the application. It may reduce networking, crypto, and terminal performance. It must not become the default without startup, CPU, memory, direct-WebRTC, and TURN measurements.

The `netgo` and `osusergo` tags produced no additional reduction because the release already uses `CGO_ENABLED=0`.

### DataChannel-only Pion build

Passing an empty media engine to Pion did not reduce the binary; the resulting amd64 binary was 10,735,800 B. The codec code remains linked through Pion's general API and `mediaengine.go`.

A build-tagged or forked Pion variant that removes audio/video codec registration and unused RTP media paths could produce a meaningful raw-size reduction. This would be a long-term maintenance project and must preserve browser interoperability, trickle ICE, ICE restart, direct connectivity, TURN, and reconnect behavior.

Replacing Pion with lower-level ICE/DTLS/SCTP code could reduce more, but would duplicate security-sensitive WebRTC implementation and is not an acceptable short-term optimization.

### Dynamic linking

A CGO/glibc build was measured at 10,786,776 B and depends on `libc.so.6`. It was larger than the static build and would lose portability across Linux distributions. It is not a useful option.

## Not recommended

- Removing `.gopclntab` or other Go runtime metadata manually.
- Disabling bounds checks with compiler internals.
- Replacing the PTY or WebSocket libraries for size alone.
- Introducing an obfuscator solely for size reduction.
- Splitting the CLI and daemon unless a separate distribution model is desired; it would not reduce the total installed code and would complicate the installer.

## Recommendation for future phases

1. Decide whether the target is download size, installed disk size, startup time, or memory footprint.
2. If the target is download size, add compressed release assets while retaining raw assets as a compatibility fallback.
3. If the target is installed disk size, evaluate a pinned UPX release in a separate release artifact and run full cross-architecture and production-style tests.
4. Keep the normal uncompressed Go build as the default until UPX reliability and security-tool compatibility are established.
5. Investigate a maintained Pion DataChannel-only build only if the remaining raw size is still a product requirement.
