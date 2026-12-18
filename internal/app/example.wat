(module
  (import "wasi_snapshot_preview1" "fd_fdstat_get"
    (func $fdstat (param i32 i32) (result i32)))
  (import "wasi_snapshot_preview1" "fd_fdstat_set_flags"
    (func $setflags (param i32 i32) (result i32)))
  (import "wasi_snapshot_preview1" "poll_oneoff"
    (func $poll (param i32 i32 i32 i32) (result i32)))
  (import "wasi_snapshot_preview1" "sock_accept"
    (func $accept (param i32 i32 i32) (result i32)))
  (import "wasi_snapshot_preview1" "fd_read"
    (func $read (param i32 i32 i32 i32) (result i32)))
  (import "wasi_snapshot_preview1" "fd_write"
    (func $write (param i32 i32 i32 i32) (result i32)))
  (import "wasi_snapshot_preview1" "fd_close"
    (func $close (param i32) (result i32)))
  (memory (export "memory") 1)
  (data (i32.const 256)
    "HTTP/1.1 200 OK\0d\0aContent-Type: text/plain; charset=utf-8\0d\0aContent-Length: 17\0d\0aConnection: close\0d\0a\0d\0aHello from Wisp!\0a")
  (func (export "_start")
    (local $fd i32)
    (local $conn i32)
    (local $err i32)
    ;; Locate the pre-opened TCP listener socket (filetype 6 = SOCKET_STREAM).
    (local.set $fd (i32.const 3))
    (block $found
      (loop $find
        (if (call $fdstat (local.get $fd) (i32.const 0))
          (then (return)))
        (br_if $found (i32.eq (i32.load8_u (i32.const 0)) (i32.const 6)))
        (local.set $fd (i32.add (local.get $fd) (i32.const 1)))
        (br $find)))
    ;; Enable non-blocking accept (FD_NONBLOCK = 4) so shutdown cancels promptly.
    (drop (call $setflags (local.get $fd) (i32.const 4)))
    ;; Read buffer iov at 40: (512, 4096); response iov at 56: (256, 116).
    (i32.store (i32.const 40) (i32.const 512))
    (i32.store (i32.const 44) (i32.const 4096))
    (i32.store (i32.const 56) (i32.const 256))
    (i32.store (i32.const 60) (i32.const 116))
    ;; Clock subscription at 80: eventType=0 (clock), relative timeout=5ms.
    (i64.store (i32.const 104) (i64.const 5000000))
    ;; Accept and serve HTTP connections until cancelled or the listener closes.
    (loop $serve
      (local.set $err (call $accept (local.get $fd) (i32.const 0) (i32.const 32)))
      (if (i32.eq (local.get $err) (i32.const 6))
        (then
          (drop (call $poll (i32.const 80) (i32.const 160) (i32.const 1) (i32.const 192)))
          (br $serve)))
      (if (local.get $err)
        (then (return)))
      (local.set $conn (i32.load (i32.const 32)))
      (drop (call $read (local.get $conn) (i32.const 40) (i32.const 1) (i32.const 48)))
      (drop (call $write (local.get $conn) (i32.const 56) (i32.const 1) (i32.const 64)))
      (drop (call $close (local.get $conn)))
      (br $serve))))
