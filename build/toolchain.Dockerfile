# Everything that the build needs. FFmpeg and zlib are the only sources of other projects that end
# up in the results, besides the runtime of wabt and the C libraries of wasi-sdk and zig.
FROM debian:trixie-slim@sha256:faa19aad47c2bab02ff384beff2e98af8a452d6a089015a639b502e123d48979
SHELL ["/bin/bash", "-o", "pipefail", "-c"]

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl gcc libc6-dev make xz-utils \
    && rm -rf /var/lib/apt/lists/*

COPY sources.txt /opt/sources.txt
# Some archives have files that only their owner may read, and any user can start the build.
RUN set -eu; \
    grep -v '^#' /opt/sources.txt | while read -r name version url sha256; do \
        curl -fsSL -o /tmp/archive "$url"; \
        echo "$sha256  /tmp/archive" | sha256sum -c -; \
        mkdir "/opt/$name"; \
        tar xf /tmp/archive -C "/opt/$name" --strip-components=1 --no-same-owner; \
        chmod -R a+rX "/opt/$name"; \
        rm /tmp/archive; \
        echo "unpacked $name $version"; \
    done

ENV PATH=/opt/wabt/bin:/opt/zig:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
