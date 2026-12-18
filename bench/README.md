# Benchmarks

Measured on Apple M4 (`darwin/arm64`), Go `go1.27.4`, using the 9.6 MiB Go WASI module built from [examples/echo](../examples/echo/main.go).

## Runner & local lifecycle

| Benchmark | What it measures | Time / op | Throughput | B / op | Allocs / op |
|---|---|---:|---:|---:|---:|
| `BenchmarkCompile` | Compile 9.6 MiB Go Wasm module | 1.91 s | 5.25 MB/s | 105.3 MB | 580,083 |
| `BenchmarkStart` | Instantiate pre-compiled module, bind port, serve first HTTP 200 | 10.9 ms | — | 16.3 MB | 113,863 |
| `BenchmarkHTTPRequest` | Steady-state `POST /` over loopback | 0.19 ms | ~5,300 req/s | 8.9 KB | 83 |
| `BenchmarkLocalUp` | End-to-end `local.Target.Up` (fork detached runner, compile, mount, bind, ready) | 1.95 s | — | 39.0 KB | 136 |
| `BenchmarkLocalDown` | End-to-end `local.Target.Down` (FIFO wakeup, stop detached runner, clean up) | 6.17 ms | — | 4.7 KB | 54 |

## Workspace snapshot & restore

| Benchmark | Payload | Time / op | Throughput | B / op | Allocs / op |
|---|---|---:|---:|---:|---:|
| `BenchmarkSnapshot/10x10KB` | 10 files (100 KiB) | 0.44 ms | 234.9 MB/s | 94.7 KB | 441 |
| `BenchmarkSnapshot/50x20KB` | 50 files (1 MiB) | 1.47 ms | 695.3 MB/s | 127.0 KB | 1,271 |
| `BenchmarkSnapshot/100x100KB` | 100 files (10 MiB) | 3.25 ms | 3,155.1 MB/s | 167.4 KB | 2,281 |
| `BenchmarkRestore/10x10KB` | 10 files (100 KiB) | 1.85 ms | 55.2 MB/s | 82.1 KB | 467 |
| `BenchmarkRestore/50x20KB` | 50 files (1 MiB) | 6.11 ms | 167.5 MB/s | 115.1 KB | 1,467 |
| `BenchmarkRestore/100x100KB` | 100 files (10 MiB) | 12.54 ms | 816.7 MB/s | 155.5 KB | 2,717 |

## Notes

- **Cold start (`BenchmarkLocalUp`, ~1.9 s)** is dominated by Wasm compilation; once compiled, instantiating a fresh guest and serving its first HTTP request takes **10.9 ms**.
- **Shutdown (`BenchmarkLocalDown`, 6.17 ms)** signals the detached runner via a per-session `stop` FIFO instead of polling a sentinel file.
- **Snapshot & restore** reuse a single 64 KiB copy buffer, cache created parent directories, and write directly with `O_CREATE|O_EXCL` when restoring into an empty workspace.

## Reproducing

```sh
go test -run=^$ -bench=. -benchmem ./internal/app
go test -run=^$ -bench='BenchmarkCompile|BenchmarkStart' -benchtime=5x -benchmem ./internal/runner
go test -run=^$ -bench=BenchmarkHTTPRequest -benchtime=2s -benchmem ./internal/runner
go test -run=^$ -bench=. -benchtime=5x -benchmem .
```
