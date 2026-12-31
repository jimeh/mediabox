# What the tests in fuzz/ need, and nothing of it gets into the built files. The compilers of the
# toolchain cannot do this: the clang of wasi-sdk only makes WebAssembly, Zig has no runtime for
# AddressSanitizer, and gcc has no fuzzer. The 32-bit libraries are for the parts of the module.
FROM debian:trixie-slim@sha256:faa19aad47c2bab02ff384beff2e98af8a452d6a089015a639b502e123d48979
SHELL ["/bin/bash", "-o", "pipefail", "-c"]

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates clang-19 clang-format-19 curl gcc \
        lib32stdc++-14-dev libc6-dev libc6-dev-i386 libclang-rt-19-dev llvm-19 make python3 xz-utils \
    && rm -rf /var/lib/apt/lists/*

COPY sources.txt /opt/sources.txt
RUN set -eu; \
    grep -E '^(ffmpeg|wabt) ' /opt/sources.txt | while read -r name version url sha256; do \
        curl -fsSL -o /tmp/archive "$url"; \
        echo "$sha256  /tmp/archive" | sha256sum -c -; \
        mkdir "/opt/$name"; \
        tar xf /tmp/archive -C "/opt/$name" --strip-components=1 --no-same-owner; \
        chmod -R a+rX "/opt/$name"; \
        rm /tmp/archive; \
        echo "unpacked $name $version"; \
    done

ENV PATH=/usr/lib/llvm-19/bin:/opt/wabt/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
