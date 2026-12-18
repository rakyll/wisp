# Benchmarks

Measured on Apple M4 (`darwin/arm64`), Go `go1.27.4`, commit `7fa709d`, using the 9.6 MiB Go WASI module built from [examples/echo](../examples/echo/main.go).

## Runner & local lifecycle

| Benchmark | What it measures | Time / op | Throughput | B / op | Allocs / op |
|---|---|---:|---:|---:|---:|
| `BenchmarkCompile` | Compile 9.6 MiB Go Wasm module | 1.91 s | 5.25 MB/s | 105.3 MB | 580,083 |
| `BenchmarkStart` | Instantiate pre-compiled module, bind port, serve first HTTP 200 | 10.9 ms | — | 16.3 MB | 113,863 |
| `BenchmarkHTTPRequest` | Steady-state `POST /` over loopback | 0.19 ms | ~5,300 req/s | 8.9 KB | 83 |
| `BenchmarkLocalUp` | End-to-end `local.Target.Up` (fork detached runner, compile, mount, bind, ready) | 1.82 s | — | 56.1 KB | 155 |
| `BenchmarkLocalDown` | End-to-end `local.Target.Down` (stop detached runner and clean up) | 161.1 ms | — | 5.3 KB | 60 |

## Workspace snapshot & restore

| Benchmark | Payload | Time / op | Throughput | B / op | Allocs / op |
|---|---|---:|---:|---:|---:|
| `BenchmarkSnapshot/10x10KB` | 10 files (100 KiB) | 0.45 ms | 227.6 MB/s | 131 KB | 440 |
| `BenchmarkSnapshot/50x20KB` | 50 files (1 MiB) | 1.44 ms | 709.2 MB/s | 1.08 MB | 1,270 |
| `BenchmarkSnapshot/100x100KB` | 100 files (10 MiB) | 4.57 ms | 2,240.7 MB/s | 3.38 MB | 2,280 |
| `BenchmarkRestore/10x10KB` | 10 files (100 KiB) | 2.58 ms | 39.7 MB/s | 132 KB | 753 |
| `BenchmarkRestore/50x20KB` | 50 files (1 MiB) | 10.36 ms | 98.8 MB/s | 1.14 MB | 2,914 |
| `BenchmarkRestore/100x100KB` | 100 files (10 MiB) | 23.79 ms | 430.4 MB/s | 3.50 MB | 5,614 |

## Notes

- **Cold start (`BenchmarkLocalUp`, ~1.8–1.9 s)** is dominated by Wasm compilation; once compiled, instantiating a fresh guest and serving its first HTTP request takes **10.9 ms**.
- **Shutdown (`BenchmarkLocalDown`, 161.1 ms)** is bounded by the 150 ms `run`-sentinel poll interval in [internal/local/local.go](../internal/local/local.go).
- **Restore** is slower than **Snapshot** because each extracted file is written via a temporary file and atomically renamed inside `os.Root`.

## Reproducing

```sh
go test -run=^$ -bench=. -benchmem ./internal/app
go test -run=^$ -bench='BenchmarkCompile|BenchmarkStart' -benchtime=5x -benchmem ./internal/runner
go test -run=^$ -bench=BenchmarkHTTPRequest -benchtime=2s -benchmem ./internal/runner
go test -run=^$ -bench=. -benchtime=5x -benchmem .
```
