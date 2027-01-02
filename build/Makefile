# Runs inside of the toolchain image, in a directory that keeps the objects. See build.sh.
#
# The names of source files and directories end up in what is built, so -ffile-prefix-map replaces
# this directory. The result is the same everywhere.

SHELL := /bin/bash
.SHELLFLAGS := -euo pipefail -c
.DELETE_ON_ERROR:
.SECONDARY:
MAKEFLAGS += --no-builtin-rules

SRC := /src
FFMPEG := /opt/ffmpeg
ZLIB := /opt/zlib
RUNTIME := /opt/wabt/share/wabt/wasm2c
SDK := /opt/wasi-sdk/bin
SCRIPTS := $(SRC)/build
PREFIX_MAP := -ffile-prefix-map=$(CURDIR)=/build

TARGETS := linux_amd64 linux_arm64 darwin_amd64 darwin_arm64 windows_amd64 windows_arm64
TRIPLE_linux_amd64 := x86_64-linux-musl
TRIPLE_linux_arm64 := aarch64-linux-musl
# The oldest macOS that Go supports.
TRIPLE_darwin_amd64 := x86_64-macos.13.0
TRIPLE_darwin_arm64 := aarch64-macos.13.0
TRIPLE_windows_amd64 := x86_64-windows-gnu
TRIPLE_windows_arm64 := aarch64-windows-gnu
SUFFIX_windows_amd64 := .exe
SUFFIX_windows_arm64 := .exe

.PHONY: modules $(TARGETS)
modules: out/embedded/module/mediabox.wasm.gz out/hostile/module/mediabox.wasm.gz

define target_rule
$(1): modules out/embedded/$(1)/mediabox$$(SUFFIX_$(1)).gz out/hostile/$(1)/mediabox$$(SUFFIX_$(1)).gz
endef
$(foreach target,$(TARGETS),$(eval $(call target_rule,$(target))))

out/%.gz: bin/%
	mkdir -p $(@D)
	gzip --best --no-name --stdout $< >$@

# --- zlib, only what unpacks ---

ZLIB_OBJECTS := $(addprefix zlib/,adler32.o crc32.o inffast.o inflate.o inftrees.o uncompr.o zutil.o)

zlib/%.o: $(ZLIB)/%.c
	mkdir -p $(@D)
	$(SDK)/clang --target=wasm32-wasip1 -O3 $(PREFIX_MAP) -c $< -o $@

zlib/libz.a: $(ZLIB_OBJECTS)
	cp $(ZLIB)/zlib.h $(ZLIB)/zconf.h zlib/
	rm -f $@
	$(SDK)/llvm-ar rcsD $@ $^

# --- FFmpeg ---

FFMPEG_LIBRARIES := $(addprefix ffmpeg/,libavformat/libavformat.a libavcodec/libavcodec.a libavutil/libavutil.a)

ffmpeg/configured: $(SCRIPTS)/configure-ffmpeg.sh zlib/libz.a
	rm -rf ffmpeg
	mkdir ffmpeg
	cd ffmpeg && $(SCRIPTS)/configure-ffmpeg.sh $(FFMPEG) $(CURDIR)
	touch $@

ffmpeg/built: ffmpeg/configured
	$(MAKE) --directory ffmpeg >ffmpeg/make.log 2>&1 || { tail -n 40 ffmpeg/make.log; exit 1; }
	touch $@

$(FFMPEG_LIBRARIES): ffmpeg/built ;

# --- the modules ---

WASI_EMULATED := process-clocks signal getpid mman
WASI_LIBRARIES := $(addprefix -lwasi-emulated-,$(WASI_EMULATED))
# log.o has to be the first one, see log.c.
MODULE_OBJECTS := $(addprefix module/,log.o codecs.o edits.o ending.o film.o fragments.o io.o json.o keys.o nowasi.o \
	order.o output.o packets.o picture.o probe.o run.o seek.o segment.o sets.o)
MODULE_FLAGS := --target=wasm32-wasip1 -std=c17 -O3 -Wall -Wextra -Werror $(PREFIX_MAP)
# 16384 pages are 1 GiB. The stack is first, so that running over its end is caught.
LINK_FLAGS := --target=wasm32-wasip1 -Wl,--max-memory=1073741824 -Wl,--stack-first -Wl,--strip-all

module/%.o: $(SRC)/module/%.c ffmpeg/configured
	mkdir -p $(@D)
	$(SDK)/clang $(MODULE_FLAGS) -Iffmpeg -isystem $(FFMPEG) -MMD -c $< -o $@
-include $(MODULE_OBJECTS:.o=.d)

bin/embedded/module/mediabox.wasm: $(MODULE_OBJECTS) $(FFMPEG_LIBRARIES) $(SCRIPTS)/check-module.sh
	mkdir -p $(@D)
	$(SDK)/clang $(LINK_FLAGS) -mexec-model=reactor -Wl,-z,stack-size=4194304 -o $@ \
		$(MODULE_OBJECTS) $(FFMPEG_LIBRARIES) zlib/libz.a -lm $(WASI_LIBRARIES)
	$(SCRIPTS)/check-module.sh $@

bin/hostile/module/mediabox.wasm: $(SRC)/hostile/hostile.c $(SCRIPTS)/check-module.sh
	mkdir -p $(@D)
	$(SDK)/clang $(MODULE_FLAGS) $(LINK_FLAGS) -nostdlib -Wl,--no-entry -o $@ $<
	$(SCRIPTS)/check-module.sh $@
	$(SDK)/clang $(MODULE_FLAGS) $(LINK_FLAGS) -nostdlib -Wl,--no-entry -DWITH_WASI -o $(@D)/wasi.wasm $<
	if $(SCRIPTS)/check-module.sh $(@D)/wasi.wasm >$(@D)/wasi.txt 2>&1; then \
		echo "check-module.sh accepts a module that imports a function of WASI" >&2; exit 1; \
	fi
	grep --quiet '^> import wasi_snapshot_preview1.fd_write ' $(@D)/wasi.txt

# --- the native programs ---

# wasm2c divides its output, so that several compilers can work on it.
GUEST_PARTS := $(addprefix guest_,$(shell seq 0 23))
RUNTIME_SOURCES := wasm-rt-impl wasm-rt-mem-impl wasm-rt-exceptions-impl
HOST_FLAGS := -O2 -DNDEBUG -fno-sanitize=all -fno-strict-aliasing $(PREFIX_MAP) \
	-DWASM_RT_MEMCHECK_GUARD_PAGES=1 -DWASM_RT_STACK_DEPTH_COUNT=1 -DWASM_RT_MAX_CALL_STACK_DEPTH=1000 \
	-DWASM_RT_TRAP_HANDLER=on_trap -DWASM_RT_GROW_FAILED_HANDLER=on_growth_refused \
	-I$(RUNTIME) -I/opt/wabt/include
export ZIG_GLOBAL_CACHE_DIR := $(CURDIR)/zig
export ZIG_LOCAL_CACHE_DIR := $(CURDIR)/zig

# Only replaces the files whose content is new, so that the others are not compiled again.
c/%/made: bin/%/module/mediabox.wasm $(SCRIPTS)/module-info.sh
	rm -rf $(@D)/new
	mkdir -p $(@D)/new
	wasm2c --module-name guest --num-outputs $(words $(GUEST_PARTS)) --output $(@D)/new/guest.c $<
	$(SCRIPTS)/module-info.sh $< $(FFMPEG)/RELEASE >$(@D)/new/module_info.h
	for file in $(@D)/new/*; do \
		cmp --silent "$$file" "$(@D)/$${file##*/}" || mv "$$file" $(@D)/; \
	done
	rm -r $(@D)/new
	touch $@

$(foreach kind,embedded hostile,$(eval $(GUEST_PARTS:%=c/$(kind)/%.c) c/$(kind)/guest.h c/$(kind)/module_info.h: c/$(kind)/made ;))

# $(1): embedded or hostile, $(2): target
define program_rules
OBJECTS_$(1)_$(2) := $$(patsubst %,o/$(1)/$(2)/%.o,main $$(RUNTIME_SOURCES) $$(GUEST_PARTS))

o/$(1)/$(2)/guest_%.o: c/$(1)/guest_%.c c/$(1)/guest.h
	mkdir -p $$(@D)
	zig cc -target $$(TRIPLE_$(2)) $$(HOST_FLAGS) -w -c $$< -o $$@

o/$(1)/$(2)/wasm-rt-%.o: $$(RUNTIME)/wasm-rt-%.c
	mkdir -p $$(@D)
	zig cc -target $$(TRIPLE_$(2)) $$(HOST_FLAGS) -w -c $$< -o $$@

o/$(1)/$(2)/main.o: $$(SRC)/host/main.c c/$(1)/guest.h c/$(1)/module_info.h
	mkdir -p $$(@D)
	zig cc -target $$(TRIPLE_$(2)) $$(HOST_FLAGS) -std=gnu17 -Wall -Wextra -Werror \
		-Wno-unused-parameter -isystem c/$(1) -Ic/$(1) -c $$< -o $$@

bin/$(1)/$(2)/mediabox$$(SUFFIX_$(2)): $$(OBJECTS_$(1)_$(2))
	mkdir -p $$(@D)
	zig cc -target $$(TRIPLE_$(2)) -O2 -s -o $$@ $$^ -lm
endef
$(foreach kind,embedded hostile,$(foreach target,$(TARGETS),$(eval $(call program_rules,$(kind),$(target)))))
