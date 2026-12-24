# The published musl CLI uses Alpine's loader and C++ runtime.
FROM alpine:3.23 AS download
ARG TARGETARCH
RUN apk add --no-cache curl libstdc++
RUN set -eu; case "$TARGETARCH" in \
    arm64) sha=70b9c629688ba8a76e15021b4b9e2ee5687e04d835d2d2f14367ea698bcca913 ;; \
    amd64) sha=a4b71ca703c143b1ee198a1d2d4c49778fc6660157098782acb94973a3ebcea1 ;; \
    *) exit 1 ;; esac; \
    mkdir -p /out/root/lib; \
    cp -L /lib/ld-musl-*.so.1 /usr/lib/libgcc_s.so.1 /usr/lib/libstdc++.so.6 /out/root/lib; \
    curl -fLsS --retry 3 "https://github.com/duckdb/duckdb/releases/download/v2.0.1/duckdb-cli-linux-$TARGETARCH-musl.tar.gz" -o cli.tar.gz; \
    echo "$sha  cli.tar.gz" | sha256sum -c -; tar -xzf cli.tar.gz -C /out duckdb

FROM scratch AS cli-musl
COPY --from=download /out/ /

# Link the upstream CLI entry point with DuckDB's own musl static archives.
FROM alpine:3.23 AS build
RUN apk add --no-cache g++ curl
WORKDIR /src
RUN curl -fLsS --retry 3 https://codeload.github.com/duckdb/duckdb/tar.gz/refs/tags/v2.0.1 -o src.tar.gz && \
    echo '1deae9d4917bd069c46c25c6ddbe51a2ef06cc7c12e6a10132af4fa0fb834a14  src.tar.gz' | sha256sum -c - && \
    tar -xzf src.tar.gz --strip-components=1 duckdb-2.0.1/tools/shell duckdb-2.0.1/src/include \
        duckdb-2.0.1/extension/loader duckdb-2.0.1/scripts/generate_static_extension_loader.py duckdb-2.0.1/LICENSE
RUN apk add --no-cache python3 && \
    python3 scripts/generate_static_extension_loader.py -o loader.c \
        core_functions parquet json icu autocomplete tpch tpcds
ARG TARGETARCH
RUN set -eu; case "$TARGETARCH" in \
    arm64) sha=d83ef54db14dd00c30aefa4d462134ae1cf09783bf8879299c34b5e38746bcb3 ;; \
    amd64) sha=16b18b670cc6e4c8b9cc6d5716dbb7eb76ec4c1043c022fe01d4e15cae0fd601 ;; \
    *) exit 1 ;; esac; \
    curl -fLsS --retry 3 "https://github.com/duckdb/duckdb/releases/download/v2.0.1/duckdb-static-libs-linux-$TARGETARCH-musl.tar.gz" -o libs.tar.gz; \
    echo "$sha  libs.tar.gz" | sha256sum -c -; tar -xzf libs.tar.gz
RUN mkdir /out && cp LICENSE /out/duckdb-LICENSE && \
    g++ -std=c++17 -O2 -DNDEBUG -DHAVE_LINENOISE=1 -DUSE_DUCKDB_SHELL_WRAPPER \
        -Itools/shell/include -Isrc/include tools/shell/shell_main.cpp \
        loader.c extension/loader/static_extension_autoregister.cpp \
        -static -s -Wl,--gc-sections,--start-group *.a -Wl,--end-group \
        -o "/out/duckdb-$TARGETARCH-static"

FROM build AS tests
# As in DuckDB's CMake build with ENABLE_UNITTEST_CPP_TESTS disabled,
# run the SQL logic tests through the original Catch runner.
RUN tar -xzf src.tar.gz --strip-components=1 \
    duckdb-2.0.1/test/unittest.cpp duckdb-2.0.1/test/include duckdb-2.0.1/test/helpers \
    duckdb-2.0.1/test/sqlite duckdb-2.0.1/test/extension/debug_fs \
    duckdb-2.0.1/third_party/catch duckdb-2.0.1/third_party/re2 duckdb-2.0.1/third_party/fmt/include && \
    sed 's/@EXT_TEST_PATH_INITIALIZER@//' test/helpers/extension_test_paths.cpp.in >paths.cpp
RUN g++ -std=c++17 -O0 -DNDEBUG -DDUCKDB_ROOT_DIRECTORY='"/"' -DDUCKDB_BUILD_DIRECTORY='"/build"' \
    -DDUCKDB_MAJOR_VERSION=2 -DDUCKDB_MINOR_VERSION=0 -DDUCKDB_PATCH_VERSION=1 \
    -Isrc/include -Ithird_party/catch -Ithird_party/re2 -Ithird_party/fmt/include -Itest/include -Itest/extension/debug_fs/include \
    test/unittest.cpp test/extension/debug_fs/*.cpp test/helpers/*.cpp paths.cpp test/sqlite/*.cpp \
    loader.c extension/loader/static_extension_autoregister.cpp \
    -static -s -Wl,--gc-sections,--start-group *.a -Wl,--end-group -o "/out/unittest-$TARGETARCH-static"

FROM scratch AS test-runner
COPY --from=tests /out/ /

FROM scratch AS cli
COPY --from=build /out/ /
