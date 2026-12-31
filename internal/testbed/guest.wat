;; A small module with the interface of the real one. The offered file is a list
;; of commands, which testbed.go describes. All numbers in it are little-endian.
(module
  (import "mediabox" "read" (func $read (param i64 i32 i32) (result i32)))
  (import "mediabox" "record" (func $record (param i32 i32 i32) (result i32)))
  (import "mediabox" "warn" (func $warn (param i32 i32 i32)))
  ;; Page 0 has constant text and the parameters, 1 to 3 have the commands, 4 to 7 what "read" returns.
  (memory (export "memory") 8 16384)
  (data (i32.const 16) "demuxer\00the packet %d is damaged\00the index is missing\00")
  (func (export "_initialize"))
  (func (export "parameters") (result i32) (i32.const 0x400))

  (func $recurse (param i32) (result i32)
    (i32.add (call $recurse (i32.add (local.get 0) (i32.const 1))) (local.get 0)))

  (func (export "run") (param $job i32) (param $flags i32) (param $size i64)
    (param $extension i64) (param $read_bytes i64) (param $requests i64) (result i32)
    (local $at i32) (local $end i32) (local $n i32) (local $command i32)
    (local.set $at (i32.const 0x10000))
    (local.set $end (i32.const 0x10000))
    (block $loaded
      (loop $load
        (local.set $n (i32.sub (i32.wrap_i64 (local.get $size))
          (i32.sub (local.get $end) (i32.const 0x10000))))
        (br_if $loaded (i32.eqz (local.get $n)))
        (if (i32.gt_u (local.get $n) (i32.const 0x10000))
          (then (local.set $n (i32.const 0x10000))))
        (local.set $n (call $read
          (i64.extend_i32_u (i32.sub (local.get $end) (i32.const 0x10000)))
          (local.get $end) (local.get $n)))
        (if (i32.le_s (local.get $n) (i32.const 0)) (then (return (i32.const -29))))
        (local.set $end (i32.add (local.get $end) (local.get $n)))
        (br $load)))

    (loop $next
      (if (i32.ge_u (local.get $at) (local.get $end)) (then (return (i32.const 0))))
      (local.set $command (i32.load8_u (local.get $at)))
      (local.set $at (i32.add (local.get $at) (i32.const 1)))

      ;; record: kind u8, length u32, bytes
      (if (i32.eq (local.get $command) (i32.const 0x6f)) (then
        (local.set $n (i32.load offset=1 (local.get $at)))
        (drop (call $record (i32.load8_u (local.get $at))
          (i32.add (local.get $at) (i32.const 5)) (local.get $n)))
        (local.set $at (i32.add (local.get $at) (i32.add (local.get $n) (i32.const 5))))
        (br $next)))
      ;; warn: level u8, length u32, bytes
      (if (i32.eq (local.get $command) (i32.const 0x77)) (then
        (local.set $n (i32.load offset=1 (local.get $at)))
        (call $warn (i32.load8_u (local.get $at))
          (i32.add (local.get $at) (i32.const 5)) (local.get $n))
        (local.set $at (i32.add (local.get $at) (i32.add (local.get $n) (i32.const 5))))
        (br $next)))
      ;; parameters: kind u8, length u32, of a record with them
      (if (i32.eq (local.get $command) (i32.const 0x70)) (then
        (drop (call $record (i32.load8_u (local.get $at)) (i32.const 0x400)
          (i32.load offset=1 (local.get $at))))
        (local.set $at (i32.add (local.get $at) (i32.const 5)))
        (br $next)))
      ;; read: offset i64, length u32
      (if (i32.eq (local.get $command) (i32.const 0x72)) (then
        (drop (call $read (i64.load (local.get $at)) (i32.const 0x40000)
          (i32.load offset=8 (local.get $at))))
        (local.set $at (i32.add (local.get $at) (i32.const 12)))
        (br $next)))
      ;; again: from the first command
      (if (i32.eq (local.get $command) (i32.const 0x61)) (then
        (local.set $at (i32.const 0x10000))
        (br $next)))
      ;; grow: 1 MiB at a time until the host refuses
      (if (i32.eq (local.get $command) (i32.const 0x67)) (then
        (loop $grow (br_if $grow (i32.ne (memory.grow (i32.const 16)) (i32.const -1))))
        (br $next)))
      ;; code: i32
      (if (i32.eq (local.get $command) (i32.const 0x63)) (then
        (return (i32.load (local.get $at)))))
      ;; loop
      (if (i32.eq (local.get $command) (i32.const 0x6c)) (then (loop $ever (br $ever))))
      ;; depth
      (if (i32.eq (local.get $command) (i32.const 0x64)) (then
        (return (call $recurse (i32.const 0)))))
      ;; pointers outside of the memory: O record, R read, W warn
      (if (i32.eq (local.get $command) (i32.const 0x4f)) (then
        (drop (call $record (i32.const 1) (i32.const -16) (i32.const 32)))))
      (if (i32.eq (local.get $command) (i32.const 0x52)) (then
        (drop (call $read (i64.const 0) (i32.const -16) (i32.const 1)))))
      (if (i32.eq (local.get $command) (i32.const 0x57)) (then
        (call $warn (i32.const 16) (i32.const -16) (i32.const 32))))
      (unreachable))
    (unreachable)))
