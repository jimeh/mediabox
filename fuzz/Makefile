# Builds the fuzzers inside of the image mediabox-fuzz, in a directory that keeps the objects. See
# scripts/test-c.sh.

SHELL := /bin/bash
.SHELLFLAGS := -euo pipefail -c
.DELETE_ON_ERROR:
MAKEFLAGS += --no-builtin-rules

SRC := /src
FFMPEG := /opt/ffmpeg
RUNTIME := /opt/wabt/share/wabt/wasm2c

.PHONY: all
all: host host-thread host-coverage

FLAGS := -g -O2 -fno-omit-frame-pointer -Wall -Wextra -Werror -MMD
# The last two are no undefined behaviour, but mistakes in code that checks lengths. Every fault
# ends the program, so that the fuzzer sees it.
MEMORY := -fsanitize=address,undefined,unsigned-integer-overflow,implicit-conversion \
	-fno-sanitize-recover=all
THREAD := -fsanitize=thread
# Says which lines have run. What the fuzzer itself prints is wrong for functions that are inlined.
COVERAGE := -fprofile-instr-generate -fcoverage-mapping

# --- the host: the real file, around the small module of the Go tests ---

# The same as HOST_FLAGS in build/Makefile, as far as main.c and the runtime depend on them.
HOST_FLAGS := -std=gnu17 -DNDEBUG -fno-strict-aliasing -Wno-unused-parameter \
	-DWASM_RT_MEMCHECK_GUARD_PAGES=1 -DWASM_RT_STACK_DEPTH_COUNT=1 -DWASM_RT_MAX_CALL_STACK_DEPTH=1000 \
	-DWASM_RT_TRAP_HANDLER=on_trap -DWASM_RT_GROW_FAILED_HANDLER=on_growth_refused \
	-isystem $(RUNTIME) -isystem /opt/wabt/include -isystem guest
# main.c gets these functions from fuzz/host.c, which has to see what the program does.
REPLACED := main _exit abort setrlimit pthread_mutex_lock pthread_cond_wait

guest/guest.h: $(SRC)/internal/testbed/guest.wasm $(SRC)/build/module-info.sh
	mkdir -p $(@D)
	$(SRC)/build/module-info.sh $< $(FFMPEG)/RELEASE >$(@D)/module_info.h
	wasm2c --module-name guest --output $(@D)/guest.c $<

# Not our code, so it is neither checked nor does it count for the coverage.
guest/guest.o: guest/guest.h
	clang $(HOST_FLAGS) -O1 -w -c guest/guest.c -o $@
guest/%.o: $(RUNTIME)/%.c guest/guest.h
	clang $(HOST_FLAGS) -O1 -w -c $< -o $@
GUEST_OBJECTS := $(addprefix guest/,guest.o wasm-rt-impl.o wasm-rt-mem-impl.o wasm-rt-exceptions-impl.o)

o/host%/main.o: $(SRC)/host/main.c guest/guest.h
	mkdir -p $(@D)
	clang $(FLAGS) $(HOST_FLAGS) $(CHECKS) -fsanitize=fuzzer-no-link \
		$(foreach name,$(REPLACED),-D$(name)=host_$(name)) -c $< -o $@
o/host%/fuzzer.o: $(SRC)/fuzz/host.c
	mkdir -p $(@D)
	clang $(FLAGS) -std=gnu17 $(CHECKS) -c $< -o $@

host o/host-memory/%.o: CHECKS := $(MEMORY)
host-thread o/host-thread/%.o: CHECKS := $(THREAD)
host-coverage o/host-coverage/%.o: CHECKS := $(COVERAGE)
host: o/host-memory/main.o o/host-memory/fuzzer.o
host-thread: o/host-thread/main.o o/host-thread/fuzzer.o
host-coverage: o/host-coverage/main.o o/host-coverage/fuzzer.o
host host-thread host-coverage: $(GUEST_OBJECTS)
	clang $(CHECKS) -fsanitize=fuzzer $^ -lm -o $@

# --- parts of the module, with the sizes of types and the alignment that wasm32 has ---

WASM32 := -m32 -malign-double

ffmpeg/configured:
	rm -rf ffmpeg
	mkdir ffmpeg
	cd ffmpeg && $(FFMPEG)/configure --cc=clang --arch=x86_32 --extra-cflags=-m32 \
		--extra-ldflags=-m32 --disable-everything --disable-autodetect --disable-asm \
		--disable-programs --disable-doc >configure.txt 2>&1 || { tail -n 30 configure.txt; exit 1; }
	touch $@

# The only sources of FFmpeg that are needed so far. They are not ours, but their memory is checked.
FFMPEG_OBJECTS := $(addprefix ffmpeg/,log2_tab.o mathematics.o rational.o)

ffmpeg/%.o: $(FFMPEG)/libavutil/%.c ffmpeg/configured
	clang $(WASM32) -g -O1 -w -fsanitize=address -DHAVE_AV_CONFIG_H -Iffmpeg -I$(FFMPEG) -c $< -o $@

# A new fuzzer for a part of the module only needs its name here.
PARTS := fragments keys segment
all: $(PARTS) $(PARTS:%=%-coverage)

MODULE_FLAGS := $(FLAGS) $(WASM32) -std=gnu17 -Wno-ignored-attributes -Wno-unknown-attributes \
	-fsanitize=fuzzer-no-link -Iffmpeg -isystem $(FFMPEG)

o/%-memory.o: $(SRC)/fuzz/%.c ffmpeg/configured
	mkdir -p $(@D)
	clang $(MODULE_FLAGS) $(MEMORY) -c $< -o $@
o/%-coverage.o: $(SRC)/fuzz/%.c ffmpeg/configured
	mkdir -p $(@D)
	clang $(MODULE_FLAGS) $(COVERAGE) -c $< -o $@

$(PARTS): %: o/%-memory.o $(FFMPEG_OBJECTS)
	clang -m32 $(MEMORY) -fsanitize=fuzzer $^ -lm -o $@
$(PARTS:%=%-coverage): %: o/%.o $(FFMPEG_OBJECTS)
	clang -m32 $(COVERAGE) -fsanitize=fuzzer,address $^ -lm -o $@

-include $(wildcard o/*.d o/*/*.d)
