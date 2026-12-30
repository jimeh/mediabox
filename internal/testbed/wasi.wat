;; Has the interface of the real module, but also wants to open files.
(module
  (import "wasi_snapshot_preview1" "path_open"
    (func (param i32 i32 i32 i32 i32 i64 i64 i32 i32) (result i32)))
  (memory (export "memory") 1 16384)
  (func (export "_initialize"))
  (func (export "run") (param i32 i32 i64 i64 i64 i64) (result i32) (i32.const 0)))
