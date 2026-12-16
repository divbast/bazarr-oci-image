# SPDX-License-Identifier: GPL-3.0-only
# SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

# Bazarr, at a stable tag on its master branch: Renovate moves these two
# in one PR, from Bazarr's GitHub releases, and its regex needs them
# adjacent and in this order. The version, without upstream's leading v,
# tags the image (app-publish.yml reads it from this line, by the name
# build.yml gives as version-arg), and the probe carries it. The commit is
# what the tag names: the fetch stage checks out the commit, checks the
# tag still names it, and go run ./cmd/divbast-pins reads it too, to lock
# the Python packages Bazarr's requirements.txt asks for.
ARG BAZARR_VERSION=1.6.2
ARG BAZARR_COMMIT=8c68f16a1e12f8e7985baeb73fb4199b5149108a
# The runtime: Docker Hardened Images' Python on Debian 13, with no shell,
# no package manager, its nonroot user 65532, and pip, setuptools and wheel,
# which DHI ships in it and nothing here runs. The app runs on its Python,
# from a venv the -dev image's Python of the same release builds: Renovate
# moves the two in one PR, and divbast-pins fails if they differ. Its
# version is also the Python the locks are generated for. CI verifies its
# signature by Docker before anything is built, as it does every stage's
# image below.
ARG RUNTIME_IMAGE=dhi.io/python:3.13.18-debian13@sha256:0a2adb09556ce899dd34c7294b312381163ab72ba9fabc848e7236854f0a7954

FROM ${RUNTIME_IMAGE} AS runtime

# DHI's libharfbuzz-dev cannot be installed: it depends on GObject
# introspection packages DHI does not build. Pillow needs only its C
# headers and the libharfbuzz.so link name, so this stage downloads that
# .deb alone, at the build and sha256 apt.lock.json locks, and keeps those
# two, which the toolchain takes beside the libharfbuzz0b they link.
FROM dhi.io/python:3.13.18-debian13-dev@sha256:4faac7ac990d828d0903e3045b8b4a76acc8823d8484f6c086ae6e4cb061ed77 AS harfbuzz
ARG TARGETARCH
# divbast-ci is the named build context ci's builds pass, which hadolint cannot know
# hadolint ignore=DL3022
COPY --from=divbast-ci share/apt-lock/apt-locked /usr/local/bin/
COPY apt.lock.json /tmp/
SHELL ["/bin/bash", "-euo", "pipefail", "-c"]
RUN rm /etc/apt/sources.list.d/debian.sources \
    && apt-locked download harfbuzz /tmp/debs \
    && install -d /out \
    && dpkg-deb --fsys-tarfile /tmp/debs/libharfbuzz-dev_*.deb \
        | tar -x -C /out --wildcards './usr/include/harfbuzz/*' './usr/lib/*/libharfbuzz.so' \
    && test -f /out/usr/include/harfbuzz/hb-ft.h \
    && rm -rf /tmp/debs /var/lib/apt/lists/*

# The tools every build stage below uses, from DHI's own repository alone:
# Debian's sources are deleted first, so apt takes nothing DHI does not
# build, and fails on anything it lacks rather than falling back. The
# packages are apt.toml's toolchain stage, installed by ci's apt-locked at
# exactly the builds apt.lock.json locks for the architecture, every
# dependency included, and nothing more: divbast-apt-lock resolves the
# lock, and Renovate moves apt.toml and regenerates it. Beside SABnzbd's
# set: the headers the compiled Python packages build against, libxml2's
# and libxslt's for lxml, the image libraries', zlib's, HarfBuzz's and
# FriBiDi's for Pillow, and libpq's, with its pg_config, for psycopg2.
# Python's headers come with the image.
FROM dhi.io/python:3.13.18-debian13-dev@sha256:4faac7ac990d828d0903e3045b8b4a76acc8823d8484f6c086ae6e4cb061ed77 AS toolchain
ARG TARGETARCH
# divbast-ci is the named build context ci's builds pass, which hadolint cannot know
# hadolint ignore=DL3022
COPY --from=divbast-ci share/apt-lock/apt-locked /usr/local/bin/
COPY apt.lock.json /tmp/
WORKDIR /tmp
SHELL ["/bin/bash", "-euo", "pipefail", "-c"]
RUN rm /etc/apt/sources.list.d/debian.sources \
    && apt-locked install toolchain \
    && rm -rf /var/lib/apt/lists/*
COPY --from=harfbuzz /out /
# The check each native binary below must pass: position-independent, bound
# at load, with a read-only relocation table, and needing no library the
# runtime image does not ship, read from that image's own tree, as
# SABnzbd's. A stage whose binaries link the packages the runtimelibs
# stage adds copies those into /runtime first, as Calibre's do.
COPY --from=runtime /usr/lib /runtime/usr/lib
RUN install -d /usr/local/bin && cat >/usr/local/bin/check-elf <<'EOF' && chmod 0755 /usr/local/bin/check-elf
#!/bin/bash
set -euo pipefail
bin=$1
# Each command's output is read to the end before it is matched: grep -q
# stops at the first match, and under pipefail the command it leaves
# writing can fail the pipeline at random. A command that fails leaves
# its output empty, so the check fails as it did.
hdr=$(readelf -h "${bin}") || hdr=
grep -q 'Type: *DYN' <<<"${hdr}" || { echo "ERROR: ${bin} is not position-independent" >&2; exit 1; }
dyn=$(readelf -d "${bin}") || dyn=
grep -Eq 'BIND_NOW|FLAGS_1.* NOW' <<<"${dyn}" || { echo "ERROR: ${bin} is not bound at load (BIND_NOW)" >&2; exit 1; }
seg=$(readelf -lW "${bin}") || seg=
grep -q GNU_RELRO <<<"${seg}" || { echo "ERROR: ${bin} has no RELRO segment" >&2; exit 1; }
for lib in $(readelf -d "${bin}" | sed -n 's/.*(NEEDED).*\[\(.*\)\]/\1/p'); do
    found=$(find /runtime -name "${lib}" -print -quit) || found=
    if [[ -z "${found}" ]]; then
        echo "ERROR: ${bin} needs ${lib}, which the runtime image does not ship" >&2
        exit 1
    fi
    echo "${bin} needs ${lib}"
done
EOF

# The system libraries the compiled Python packages load beyond the
# runtime's own, from DHI's repository, as Calibre's runtimelibs stage
# takes its own: apt.toml's runtimelibs stage, each .deb downloaded by
# ci's apt-locked at the build and sha256 apt.lock.json locks for the
# architecture, and unpacked into /out, which the image takes as it is. A runtime has no dpkg to install them, so each package's
# control file goes to /var/lib/dpkg/status.d/<name>, as DHI lists the
# runtime's own packages there, and the scanners read it. The list is the
# packages the built extensions link, and every package those depend on,
# as divbast-apt-lock resolved them against the runtime's packages: libxml2 and
# libxslt1.1, which holds libexslt too, for lxml, with the libgcrypt20 and
# libgpg-error0 libexslt links; libjpeg62-turbo, libtiff6, libwebp7,
# libwebpmux3, libwebpdemux2, libavif16, libfreetype6, libharfbuzz0b,
# libfribidi0, liblcms2-2 and libopenjp2-7 for Pillow, with what those
# link: libpng16-16t64 and libbrotli1 for FreeType, libsharpyuv0 for WebP,
# libdeflate0, libjbig0 and liblerc4 for TIFF, the AV1 codecs libaom3,
# libdav1d7, libgav1-1, librav1e0.7 and libsvtav1enc2 with libyuv0,
# libabsl20240722 and libatomic1 for AVIF, and GLib, with its libmount1,
# libblkid1, libselinux1 and libpcre2-8-0, and libgraphite2-3 for
# HarfBuzz; and libpq5 for psycopg2, with the Kerberos, LDAP and SASL
# libraries it links. zlib comes with the runtime. apt-get check then
# proves every package's dependencies are met by the runtime's packages
# and these. No maintainer script runs, and none is needed: the libraries
# are found in the loader's default directories. What only a maintainer
# script or a person would use goes: the manuals, libgcrypt's clean-up
# script, Kerberos's empty mechanism list, and GLib's three helper
# programs and its empty schema and module folders, which nothing in the
# image runs or reads.
FROM toolchain AS runtimelibs
ARG TARGETARCH
COPY --from=runtime /var/lib/dpkg/status.d /runtime/var/lib/dpkg/status.d
SHELL ["/bin/bash", "-euo", "pipefail", "-c"]
WORKDIR /tmp/debs
RUN apt-locked download runtimelibs /tmp/debs; \
    install -d /out/var/lib/dpkg/status.d; \
    for deb in /tmp/debs/*.deb; do \
        name=$(dpkg-deb -f "${deb}" Package); \
        if [[ -e "/runtime/var/lib/dpkg/status.d/${name}" ]]; then \
            echo "ERROR: the runtime already ships ${name}" >&2; \
            exit 1; \
        fi; \
        dpkg-deb -x "${deb}" /out; \
        dpkg-deb -f "${deb}" >"/out/var/lib/dpkg/status.d/${name}"; \
    done; \
    for f in /runtime/var/lib/dpkg/status.d/* /out/var/lib/dpkg/status.d/*; do \
        sed '1a Status: install ok installed' "${f}"; \
        echo; \
    done >/tmp/status; \
    if ! apt-get check -o Dir::State::status=/tmp/status >/tmp/check 2>&1; then \
        cat /tmp/check >&2; \
        echo "ERROR: a runtime package needs one apt.lock.json does not download: add it to the runtimelibs stage of apt.toml and regenerate the lock" >&2; \
        exit 1; \
    fi; \
    rm -rf /out/usr/share/man /out/usr/share/lintian /out/usr/share/bug /out/usr/share/doc-base \
        /out/usr/share/libgcrypt20 /out/etc/gss \
        /out/usr/lib/*/glib-2.0 /out/usr/lib/*/gio /out/usr/share/glib-2.0 \
        /tmp/debs/*.deb /tmp/status /tmp/check /var/lib/apt/lists/*; \
    echo "$(find /out/var/lib/dpkg/status.d -type f | wc -l) packages unpacked"

# Bazarr's tree, at the path it has in the runtime, as upstream's own
# release zip holds it: the commit fetched by its hash, which git checks,
# and the tag asked for separately, peeled, since Bazarr's are annotated,
# so a tag moved upstream fails the build instead of shipping a commit no
# release names. Bazarr signs neither its tags nor its commits, so the
# commit pin is the whole check. The fetch and the tag lookup each get
# three retries, 10s, 30s and 90s apart, so one dropped connection does
# not cost the daily slot. .git goes once checked.
#
# /src keeps the whole tree, for the frontend stage, which builds the UI
# the zip carries. /app gets what upstream's .github/files_to_copy names,
# which is all Bazarr runs from; the frontend's build joins it in the app
# stage. Upstream's zip also holds VERSION, which bazarr/main.py reads
# from beside bazarr/, with its v, and strips; and the package_info file
# bazarr/init.py reads from beside the install folder, whose
# UpdateMethod=docker turns Bazarr's own updater off. Nothing under libs/
# or custom_libs/ may be compiled: Python puts both ahead of everything
# the image builds, and no scan sees inside them.
FROM toolchain AS fetch
ARG BAZARR_VERSION
ARG BAZARR_COMMIT
COPY build/check-libs.sh /usr/local/bin/check-libs
SHELL ["/bin/bash", "-euo", "pipefail", "-c"]
RUN retry() { \
        for delay in 10 30 90; do "$@" && return 0; sleep "${delay}"; done; \
        "$@"; \
    }; \
    git init -q /src; \
    git -C /src remote add origin https://github.com/morpheus65535/bazarr.git; \
    retry git -C /src fetch -q --depth 1 origin "${BAZARR_COMMIT}"; \
    git -C /src checkout -q --detach FETCH_HEAD; \
    head=$(git -C /src rev-parse HEAD); \
    test "${head}" = "${BAZARR_COMMIT}"; \
    retry git -C /src ls-remote origin \
        "refs/tags/v${BAZARR_VERSION}" "refs/tags/v${BAZARR_VERSION}^{}" >/tmp/tag; \
    tagged=$(awk -v tag="refs/tags/v${BAZARR_VERSION}" \
        '$2 == tag "^{}" { peeled = $1 } $2 == tag { plain = $1 } END { print (peeled != "" ? peeled : plain) }' /tmp/tag); \
    if [[ "${tagged}" != "${BAZARR_COMMIT}" ]]; then \
        echo "tag v${BAZARR_VERSION} names '${tagged}', the Containerfile pins ${BAZARR_COMMIT}" >&2; \
        exit 1; \
    fi; \
    rm -rf /src/.git /tmp/tag
# Four changes, each a patch in build/patches that says why: three to
# Bazarr's own code, and one to a bundled library's code. main-wait.patch:
# bazarr/main.py waits, 5 s at most, for the request thread that shuts
# Bazarr down or restarts it, so that the thread writes its stop or
# restart file before the process ends. stop-jobs.patch: on SIGINT,
# app/server.py stops the scheduler and the job queue's pending jobs, and
# waits, 2 s at most, for running jobs to end before the database closes.
# knowit-version.patch, the bundled library's: knowit, which Bazarr
# vendors in libs/, reads MediaInfoLib's version through a handle of its
# own, not through the buffer MediaInfoLib shares between threads.
# config-hostname.patch: app/config.py sets general.hostname back to a
# string after each validation, the start's and each save's, once
# Dynaconf's TOML parsing of the defaults is done, and a save keeps it a
# string. Each is applied only where it fits exactly: for
# the first, start() still the file's last line and waitress's request
# threads still named waitress-N; for the second, the job queue still
# running each job in a thread whose target is its _run_job, behind
# _queue_lock, with its pending and running jobs in deques, and the
# scheduler still an aps_scheduler with get_running_tasks; for the third,
# knowit still taking the handle from pymediainfo's _get_library and
# asking for the version with no handle, and pymediainfo still giving each
# caller a handle from MediaInfo_New; for the fourth, the hostname
# validator still defaulting to platform.node() with is_type_of=str, the
# validation loop still ending on stop_bazarr(EXIT_VALIDATION_ERROR), a
# save still validated with settings.validators.validate(), and str_keys
# still as upstream lists it; and for all four, every line of the
# patch's context as it was.
COPY build/patches/main-wait.patch build/patches/stop-jobs.patch build/patches/knowit-version.patch build/patches/config-hostname.patch /tmp/patches/
WORKDIR /src
RUN if ! { [[ "$(tail -n 1 bazarr/main.py)" == '    webserver.start()' ]] \
        && grep -qF 'name=f"waitress-{thread_no}"' libs/waitress/task.py \
        && git apply --check /tmp/patches/main-wait.patch; }; then \
        echo "ERROR: build/patches/main-wait.patch does not fit Bazarr ${BAZARR_VERSION}: bazarr/main.py must end with webserver.start(), and libs/waitress/task.py must name its threads waitress-N. Check whether upstream still needs the wait, then update or remove the patch" >&2; \
        exit 1; \
    fi \
    && if ! { grep -qF 'job_thread = Thread(target=self._run_job)' bazarr/app/jobs_queue.py \
        && grep -qF 'with self._queue_lock:' bazarr/app/jobs_queue.py \
        && grep -qF 'self.jobs_pending_queue = deque()' bazarr/app/jobs_queue.py \
        && grep -qF 'self.jobs_running_queue = deque()' bazarr/app/jobs_queue.py \
        && grep -qF 'self.aps_scheduler = BackgroundScheduler(' bazarr/app/scheduler.py \
        && grep -qF 'def get_running_tasks(self):' bazarr/app/scheduler.py \
        && git apply --check /tmp/patches/stop-jobs.patch; }; then \
        echo "ERROR: build/patches/stop-jobs.patch does not fit Bazarr ${BAZARR_VERSION}: app/jobs_queue.py must run each job in a Thread whose target is self._run_job, behind self._queue_lock, with jobs_pending_queue and jobs_running_queue deques, and app/scheduler.py must keep aps_scheduler and get_running_tasks. Check whether upstream still closes its database under running jobs on a stop, then update or remove the patch" >&2; \
        exit 1; \
    fi \
    && if ! { grep -qF 'lib, handle, lib_version_str, lib_version = MediaInfo._get_library(candidate)' libs/knowit/providers/mediainfo.py \
        && grep -qF 'version = MediaInfoExecutor._get_version(lib.MediaInfo_Option(None, "Info_Version", ""))' libs/knowit/providers/mediainfo.py \
        && grep -qF 'handle = lib.MediaInfo_New()' libs/pymediainfo/__init__.py \
        && git apply --check /tmp/patches/knowit-version.patch; }; then \
        echo "ERROR: build/patches/knowit-version.patch does not fit Bazarr ${BAZARR_VERSION}: libs/knowit/providers/mediainfo.py must take the handle from MediaInfo._get_library and ask for the version with MediaInfo_Option(None, ...), and libs/pymediainfo must open each handle with MediaInfo_New. Check whether the bundled knowit still asks MediaInfoLib with no handle, then update or remove the patch" >&2; \
        exit 1; \
    fi \
    && if ! { grep -qF "    Validator('general.hostname', must_exist=True, default=platform.node(), is_type_of=str)," bazarr/app/config.py \
        && grep -qF '            stop_bazarr(EXIT_VALIDATION_ERROR)' bazarr/app/config.py \
        && grep -qF "str_keys = ['chmod', 'log_include_filter', 'log_exclude_filter', 'password', 'f_password', 'hashed_password']" bazarr/app/config.py \
        && grep -qF '        settings.validators.validate()' bazarr/app/config.py \
        && git apply --check /tmp/patches/config-hostname.patch; }; then \
        echo "ERROR: build/patches/config-hostname.patch does not fit Bazarr ${BAZARR_VERSION}: app/config.py must default general.hostname to platform.node() with is_type_of=str, end its validation loop on stop_bazarr(EXIT_VALIDATION_ERROR), validate a save with settings.validators.validate() before it writes, and list str_keys as upstream did. Check whether upstream still lets Dynaconf turn the hostname into a number, then update or remove the patch" >&2; \
        exit 1; \
    fi \
    && git apply /tmp/patches/main-wait.patch \
    && git apply /tmp/patches/stop-jobs.patch \
    && git apply /tmp/patches/knowit-version.patch \
    && git apply /tmp/patches/config-hostname.patch \
    && install -d /app \
    && cp -a bazarr custom_libs libs bazarr.py requirements.txt postgres-requirements.txt migrations /app/ \
    && echo "v${BAZARR_VERSION}" >/app/VERSION \
    && printf '%s\n' \
        "PackageVersion=${BAZARR_VERSION}" \
        "PackageAuthor=[divbast](https://github.com/divbast/bazarr-oci-image)" \
        "UpdateMethod=docker" \
        "Branch=master" >/package_info \
    && check-libs /app

# The frontend, which upstream's zip carries built and its git tree does
# not: on DHI's node -dev image, of the major frontend/.nvmrc names, which
# test/upstream checks. npm ci installs what package-lock.json locks and
# nothing else, and --ignore-scripts keeps every package's install script
# from running: the lockfile's @parcel/watcher, fsevents and msw have
# one, none is needed to build, and the prepare script sets up husky's git
# hooks. vite writes the build into frontend/build.
FROM dhi.io/node:24.24.0-debian13-dev@sha256:9d6d0834b09e611ed84ee29b558180d27a9ad3b0aded359717dcace07b7b3fe8 AS frontend
SHELL ["/bin/bash", "-euo", "pipefail", "-c"]
WORKDIR /src/frontend
COPY --from=fetch /src/frontend/ ./
RUN retry() { \
        for delay in 10 30 90; do "$@" && return 0; sleep "${delay}"; done; \
        "$@"; \
    }; \
    retry npm ci --ignore-scripts --no-audit --no-fund \
    && npm run build \
    && test -f build/index.html

# Bazarr's tree whole: what the fetch stage left in /app, and the frontend
# built above.
FROM fetch AS app
COPY --from=frontend /src/frontend/build /app/frontend/build

# The Python packages, from uv.lock, which go run ./cmd/divbast-pins
# resolves from python/sources.toml. uv, copied in by digest, exports
# three requirements files from it, offline, each with every file's
# sha256: the app's set, the build group's backends, and the vendored
# group's releases, as vendored.lock. pip fetches every file and checks
# it against those sha256s: the build group as wheels alone, which go
# into a venv of their own that never ships; then the app's set and the
# vendored releases, each a pure wheel where one exists and else its
# source release. pip reads each source release's metadata through its
# build backend, from that venv, while the network is on: the backends
# are the build group's own, held to their sha256s, and every build
# after that runs with no network at all. The Rust crates of each source
# release that carries a Cargo.lock are fetched with it, by cargo, which
# checks each against that Cargo.lock. Each fetch gets three retries,
# 10s, 30s and 90s apart, so one dropped connection does not cost the
# daily slot.
FROM toolchain AS deps
COPY --from=ghcr.io/astral-sh/uv:0.13.13@sha256:b22461f453ec935bce4a4c3f81f6a0b108868936a28d19ba268187a561bb27af /uv /usr/local/bin/uv
COPY pyproject.toml uv.lock python/pip_check.py /src/
SHELL ["/bin/bash", "-euo", "pipefail", "-c"]
RUN --network=none export UV_NO_CACHE=1 UV_PYTHON_DOWNLOADS=never; \
    uv export --project /src --frozen --no-emit-project --hashes --no-dev -o /src/app.txt; \
    uv export --project /src --frozen --no-emit-project --hashes --only-group build -o /src/build.txt; \
    uv export --project /src --frozen --no-emit-project --hashes --only-group vendored -o /src/vendored.lock
RUN retry() { \
        for delay in 10 30 90; do "$@" && return 0; sleep "${delay}"; done; \
        "$@"; \
    }; \
    install -d /dl; \
    retry python3 -m pip download --no-cache-dir --no-deps --require-hashes --only-binary=:all: -d /dl -r /src/build.txt
RUN --network=none python3 -m venv /opt/build \
    && /opt/build/bin/pip install --no-index --find-links /dl --no-deps --require-hashes -r /src/build.txt
# --platform any with --implementation py and --abi none admits a pure
# wheel alone, so a package with C or Rust code comes as its source
# release; pip still reads each requirement's marker for this Python and
# architecture. meson runs ninja as a program, so the build venv's bin/
# comes first on PATH. A package in both app.txt and vendored.lock fails
# here, loudly, with pip's double-requirement error.
RUN retry() { \
        for delay in 10 30 90; do "$@" && return 0; sleep "${delay}"; done; \
        "$@"; \
    }; \
    export PATH="/opt/build/bin:${PATH}"; \
    retry /opt/build/bin/pip download --no-cache-dir --no-deps --require-hashes \
        --no-build-isolation --platform any --implementation py --abi none -d /dl \
        -r /src/app.txt -r /src/vendored.lock; \
    shopt -s nullglob; \
    export CARGO_HOME=/cargo; \
    for sdist in /dl/*.tar.gz; do \
        listing=$(tar -tzf "${sdist}"); \
        top=${listing%%/*}; \
        if grep -qx "${top}/Cargo.lock" <<<"${listing}"; then \
            tar -xzf "${sdist}" -C /tmp "${top}/Cargo.toml" "${top}/Cargo.lock"; \
            tar -xzf "${sdist}" -C /tmp --wildcards "${top}/src/*" 2>/dev/null || true; \
            retry cargo fetch --locked --manifest-path "/tmp/${top}/Cargo.toml"; \
            rm -rf "/tmp/${top:?}"; \
        fi; \
    done
# Then, with no network at all, every source release into a wheel.
# --check-build-dependencies holds each build to what its pyproject.toml
# asks for, from the build venv, whose bin/ comes first on PATH, since
# meson runs ninja as a program. Every extension is linked bound at load,
# with a read-only relocation table, and compiled with a stack protector
# and FORTIFY_SOURCE: setuptools compiles with Python's own flags, which
# have the stack protector and its -O2, and adds CPPFLAGS to them, and
# LDFLAGS to Python's link flags. CFLAGS would replace Python's flags, not
# add to them, so they are set for numpy alone, whose meson reads none of
# Python's, beside meson's own -O3. numpy finds no BLAS library, and uses
# the LAPACK routines it carries.
#
# numpy and Pillow each build on their own. numpy builds from its own
# entry of the app's set, so pip still holds it to its sha256s. Pillow
# builds from its source release by its path, since pip gives a
# requirements file's packages no build options, and the same options for
# every package would reach meson-python, which refuses an option it does
# not know; the file's sha256 is checked to be one the app's set names
# for it first. Each codec the image's libraries give Pillow is required,
# so a header that goes missing fails its build. Raqm, the text layout
# library, which DHI does not build, comes from the copy Pillow's source
# release carries, on DHI's HarfBuzz and FriBiDi. XCB stays off: it only
# captures an X server's screen, and the image has none.
RUN --network=none export PATH="/opt/build/bin:${PATH}" CARGO_HOME=/cargo CARGO_NET_OFFLINE=true OPENSSL_NO_VENDOR=1 \
        LDFLAGS="-Wl,-z,relro,-z,now" \
    && part() { awk -v pick="$1" -v want="$2" \
        '/^#/ { next } /^[^ ]/ { name = $1; sub(/[=;].*/, "", name); keep = ((name ~ "^(" pick ")$") == want) } keep' \
        /src/app.txt >"/tmp/$3.txt"; } \
    && part 'numpy|pillow' 0 others \
    && part numpy 1 numpy \
    && test "$(grep -c '^numpy==' /tmp/numpy.txt)" = 1 \
    && ! grep -Eq '^(numpy|pillow)==' /tmp/others.txt \
    && wheel() { /opt/build/bin/pip wheel --no-index --find-links /dl --no-deps --no-build-isolation \
        --check-build-dependencies -w /wheels "$@"; } \
    && CPPFLAGS="-D_FORTIFY_SOURCE=3" wheel --require-hashes -r /tmp/others.txt \
    && CFLAGS="-fstack-protector-strong -D_FORTIFY_SOURCE=3" CXXFLAGS="-fstack-protector-strong -D_FORTIFY_SOURCE=3" \
        wheel --require-hashes -r /tmp/numpy.txt \
    && version=$(awk '/^pillow==/ { v = $1; sub(/^pillow==/, "", v); print v; exit }' /src/app.txt) \
    && sum=$(sha256sum "/dl/pillow-${version}.tar.gz") \
    && awk '/^[^ ]/ { inside = /^pillow==/ } inside' /src/app.txt | grep -q -- "--hash=sha256:${sum%% *}" \
    && CPPFLAGS="-D_FORTIFY_SOURCE=3" wheel "/dl/pillow-${version}.tar.gz" \
        -C zlib=enable -C jpeg=enable -C jpeg2000=enable -C tiff=enable -C webp=enable -C avif=enable \
        -C freetype=enable -C raqm=enable -C raqm=vendor -C lcms=enable -C xcb=disable \
    && rm /tmp/others.txt /tmp/numpy.txt
# The releases vendored.lock pins, which replace upstream's own copies in
# Bazarr's libs/ further down, as wheels of their own: each pure wheel as
# PyPI serves it, and each source release built here. Every one must be
# pure Python, as libs/ is: msgpack's source release builds its C
# extension unless MSGPACK_PUREPYTHON is set, and with it set, builds
# none, so msgpack runs its own pure-Python fallback, as upstream's copy
# does.
RUN --network=none shopt -s nullglob \
    && if grep -Eq '^[A-Za-z0-9]' /src/vendored.lock; then \
        MSGPACK_PUREPYTHON=1 /opt/build/bin/pip wheel --no-index --find-links /dl --no-deps --no-build-isolation \
            --check-build-dependencies --require-hashes -r /src/vendored.lock -w /vendored; \
    fi \
    && for whl in /vendored/*.whl; do \
        if [[ "${whl}" != *-none-any.whl ]]; then echo "ERROR: ${whl} is not pure Python" >&2; exit 1; fi; \
    done
# The app's venv, at the path it has in the runtime, with no pip of its
# own: every wheel installed into it by the build venv's pip, then pip's
# own check that each package's requirements are met there, judged by
# python/pip_check.py: a missing package passes only if pyproject.toml's
# override-dependencies drops it, from python/sources.toml's drop, as uv
# did; any other answer of pip's fails. setuptools is
# one of them, since Bazarr's start-up imports it, but neither pip nor
# wheel is. Then every shared object in it must pass check-elf, against
# the runtime's libraries and the runtimelibs stage's, and must call the
# stack protector's check, so a build that drops the flags fails here.
# numpy's _operand_flag_tests alone is let off: a test module whose two
# functions keep no array and no local whose address is taken, which is
# all -fstack-protector-strong guards; the build fails once it is gone,
# so the exemption goes with it. Each package must also call FORTIFY's
# checked libc functions from at least one of its extensions: one build
# gives all of a package's extensions the same flags, and an extension
# whose copies all go into memory whose size the compiler cannot know
# keeps the plain calls, since FORTIFY has nothing to check there. And
# Pillow must have every codec
# those libraries give it, so a library that goes missing fails here,
# not when a picture is first opened.
COPY --from=runtimelibs /out/usr/lib /runtime/usr/lib
RUN --network=none python3 -m venv --without-pip /app/venv \
    && /opt/build/bin/pip --python /app/venv/bin/python install --no-index --no-deps --no-compile /wheels/*.whl \
    && python3 -I /src/pip_check.py /src/pyproject.toml /opt/build/bin/pip --python /app/venv/bin/python check \
    && site=$(/app/venv/bin/python -c 'import sysconfig; print(sysconfig.get_path("purelib"))') \
    && for tool in pip wheel; do \
        if [[ -e "${site}/${tool}" ]]; then echo "ERROR: the venv holds ${tool}" >&2; exit 1; fi; \
    done \
    && find /app/venv -type f \( -name '*.so' -o -name '*.so.*' \) -print0 | sort -z | xargs -0 -n1 check-elf \
    && exempt="${site}/numpy/_core/_operand_flag_tests.cpython-313-$(uname -m)-linux-gnu.so" \
    && test -f "${exempt}" \
    && unguarded=$(while IFS= read -r -d '' so; do \
        syms=$(readelf --dyn-syms -W "${so}"); \
        if [[ "${so}" != "${exempt}" ]] && ! grep -q ' UND __stack_chk_fail' <<<"${syms}"; then echo "${so}"; fi; \
    done < <(find /app/venv -type f \( -name '*.so' -o -name '*.so.*' \) -print0 | sort -z)) \
    && if [[ -n "${unguarded}" ]]; then \
        echo "ERROR: these were built without a stack protector:" >&2; echo "${unguarded}" >&2; exit 1; \
    fi \
    && for pkg in PIL _webrtcvad lxml numpy psycopg2; do \
        fortified=0; \
        while IFS= read -r -d '' so; do \
            syms=$(readelf --dyn-syms -W "${so}"); \
            if grep -Eq ' UND __[a-z0-9_]+_chk(@| |$)' <<<"${syms}"; then fortified=1; fi; \
        done < <(find "${site}" -path "${site}/${pkg}*" -name '*.so' -print0); \
        if ((!fortified)); then echo "ERROR: no extension of ${pkg} was built with FORTIFY_SOURCE" >&2; exit 1; fi; \
    done \
    && /app/venv/bin/python -I -c 'import sys; from PIL import features; \
missing = [f for f in ("jpg", "jpg_2000", "libtiff", "zlib", "webp", "avif", "freetype2", "raqm", "littlecms2") if not features.check(f)]; \
sys.exit("ERROR: Pillow was built without " + ", ".join(missing)) if missing else print("Pillow: every codec")'
# Bazarr's own tree, from the app stage, beside the venv.
COPY --from=app /app /app
# Then each of those releases over upstream's copy in libs/, which Bazarr
# puts in front of sys.path, so its copies are the ones that run: the
# releases that fix the advisories the scan reports in the copies Bazarr
# ships, and everything else in libs/ and custom_libs/ as upstream ships
# it. First replace_libs.py's own test, test_replace_libs.py, runs it
# against fixtures, each way it must fail included, so a check that stops
# working fails the build. Then pip installs the releases into a folder of
# their own, with no bytecode, which the step below compiles, and the
# direct_url.json pip writes in each .dist-info, naming the wheel's path
# here, goes, with its RECORD line, so each matches the release PyPI
# serves; replace_libs.py then removes each old copy, its files and its
# .dist-info, and copies the new one in. It fails
# the build when upstream's copy is already as new as the pin, which then
# helps nothing and goes; and unless libs/ then holds each at its pin
# alone, with no file of the old copy left, and every requirement the
# packages in libs/ make of it met. libs/ must still hold nothing
# compiled.
COPY build/check-libs.sh /usr/local/bin/check-libs
COPY build/replace_libs.py build/test_replace_libs.py /usr/local/lib/replace-libs/
RUN --network=none /opt/build/bin/python -I /usr/local/lib/replace-libs/test_replace_libs.py
RUN --network=none shopt -s nullglob \
    && wheels=(/vendored/*.whl) \
    && if ((${#wheels[@]})); then \
        /opt/build/bin/pip install --no-index --no-deps --no-compile --target /tmp/vendored "${wheels[@]}"; \
    else \
        install -d /tmp/vendored; \
    fi \
    && for info in /tmp/vendored/*.dist-info; do \
        rm -f "${info}/direct_url.json"; \
        sed -i '/\.dist-info\/direct_url\.json,/d' "${info}/RECORD"; \
    done \
    && /opt/build/bin/python -I /usr/local/lib/replace-libs/replace_libs.py /app/libs /tmp/vendored /src/vendored.lock \
    && check-libs /app \
    && rm -rf /tmp/vendored
# Bytecode at optimisation level 0, which is how Bazarr's launcher and the
# process it starts run (plain python3, no -O), compiled now since the root
# is read-only at run time. A hash-based .pyc that is never checked against
# its source needs no timestamp, so the same sources give the same files.
# pip installs with --no-compile and compileall forces (-f): compileall
# leaves a file it finds current whatever mode it is asked for, so a
# timestamp .pyc pip or a build step wrote would stay, and goes stale once
# the export rewrites every mtime.
# Then /app is made root's, directories 0755 and files 0644, but for the
# venv's commands and the compiled libraries. Last, the venv's interpreter,
# as it names itself once it runs as the venv's, for the probe stage to
# build into divbast-bazarr, which runs Bazarr's launcher with it.
RUN --network=none python3 -m compileall -q -f -j0 --invalidation-mode unchecked-hash /app/venv/lib /app \
    && chown -R 0:0 /app \
    && find /app -type d -exec chmod 0755 {} + \
    && find /app -type f ! -path '/app/venv/bin/*' ! -name '*.so' ! -name '*.so.*' -exec chmod 0644 {} + \
    && /app/venv/bin/python -I -c 'import sys; assert sys.prefix != sys.base_prefix, "not a venv"; print(sys.executable)' >/python-path

# The native tools the app runs, unrar, FFmpeg and MediaInfo, come from
# divbast/native-tools' carriers, each named by tag and digest so Renovate
# moves the digest, and verified by ci's divbast-verify-images before the
# build. Each carrier holds an SBOM of what its tool was built from. No
# image scan sees these binaries, so the app declares them: this stage
# appends each carrier's components, as the carrier wrote them, to an SBOM
# of its own, adding only a path property, where the tool sits in the
# image. The label below names the file, which divbast/ci's scan reads. A
# carrier that stops listing a tool, or lists a component with neither a
# cpe nor a purl, fails the build here.
FROM toolchain AS sbom
ARG BAZARR_VERSION
ARG BAZARR_COMMIT
COPY build/patches/main-wait.patch build/patches/stop-jobs.patch build/patches/knowit-version.patch build/patches/config-hostname.patch /tmp/patches/
COPY --from=ghcr.io/divbast/unrar:latest@sha256:f034f5ea8abac232b005d437e84d6212e72b4c8ec1e197f4bb4c0ed766d7c327 /records/sbom.cdx.json /tmp/sbom/unrar.cdx.json
COPY --from=ghcr.io/divbast/ffmpeg:bazarr@sha256:31aa0854ee55c17e62dfd37471946232adcb32a37690bc3e5ec7fb8b8cf3e4e7 /records/sbom.cdx.json /tmp/sbom/ffmpeg.cdx.json
COPY --from=ghcr.io/divbast/mediainfo:latest@sha256:b1285f7a109271c42909cb79c487a50db674413dd4936e097690fd7026e95a3b /records/sbom.cdx.json /tmp/sbom/mediainfo.cdx.json
SHELL ["/bin/bash", "-euo", "pipefail", "-c"]
RUN install -d /out \
    && python3 - >/out/sbom.cdx.json <<'EOF'
import json, os, sys

# Where each carrier's tools sit in the image. MediaInfoLib, ZenLib and the
# code MediaInfoLib bundles are in both mediainfo and libmediainfo.so.0.
bin_dir = "/usr/local/bin/"
lib = "/usr/local/mediainfo/lib/libmediainfo.so.0"
carriers = {
    "unrar": {"unrar": [bin_dir + "unrar"]},
    "ffmpeg": {"ffmpeg": [bin_dir + "ffmpeg", bin_dir + "ffprobe"]},
    "mediainfo": {"mediainfo": [bin_dir + "mediainfo"]},
}
in_both = [bin_dir + "mediainfo", lib]
# Each must be in the SBOM, with the version its carrier gave it.
expected = {"unrar", "ffmpeg", "mediainfo", "MediaInfoLib", "ZenLib"}

components = []
for carrier, paths in carriers.items():
    with open(f"/tmp/sbom/{carrier}.cdx.json") as f:
        doc = json.load(f)
    for c in doc["components"]:
        name = c["name"]
        if not (c.get("cpe") or c.get("purl")):
            sys.exit(f"ERROR: {carrier}'s component {name} has no cpe or purl")
        where = paths.get(name, in_both if carrier == "mediainfo" else None)
        if where is None:
            sys.exit(f"ERROR: {carrier}'s component {name} has no path in the image")
        c.setdefault("properties", []).extend({"name": "path", "value": p} for p in where)
        components.append(c)
missing = expected - {c["name"] for c in components}
if missing:
    sys.exit("ERROR: the carriers' SBOMs lack " + ", ".join(sorted(missing)))

# Bazarr itself: the commit it is built from, and the four changes made
# to what it ships, build/patches/main-wait.patch, stop-jobs.patch,
# knowit-version.patch and config-hostname.patch, each whole, in the order
# the build applies them, as its pedigree. The third is to its bundled
# knowit, which upstream ships in Bazarr's own tree, libs/, and so is
# Bazarr's pedigree too.
version, commit = os.environ["BAZARR_VERSION"], os.environ["BAZARR_COMMIT"]
patches = []
for name in ("main-wait.patch", "stop-jobs.patch", "knowit-version.patch", "config-hostname.patch"):
    with open("/tmp/patches/" + name) as f:
        patches.append({"type": "unofficial", "diff": {"text": {"contentType": "text/x-diff", "content": f.read()}}})
components.insert(0, {
    "type": "application",
    "name": "bazarr",
    "version": version,
    "purl": f"pkg:github/morpheus65535/bazarr@v{version}",
    "licenses": [{"license": {"id": "GPL-3.0-only"}}],
    "properties": [{"name": "path", "value": "/app"}],
    "pedigree": {
        "commits": [{"uid": commit, "url": f"https://github.com/morpheus65535/bazarr/commit/{commit}"}],
        "patches": patches,
    },
})
json.dump({
    "bomFormat": "CycloneDX",
    "specVersion": "1.6",
    "version": 1,
    "components": components,
}, sys.stdout, indent=2)
print()
EOF

# The image's own command: PID 1 around Bazarr's launcher, and the
# HEALTHCHECK's probe. Static, on the standard library and go.yaml.in/yaml,
# which go.sum holds to its hash. It carries Bazarr's version, and the
# venv's interpreter as the deps stage found it.
FROM dhi.io/golang:1.27.4-debian13-dev@sha256:9a8a57d2e4e8b8539d502f819a8fd9d2827b2fe9da344b0d9a10ecff708165cf AS probe
ARG BAZARR_VERSION
WORKDIR /src
# go.mod's replace names ./.ci, which the build context leaves out: the
# command imports nothing from divbast/ci, so Go never looks for it
COPY go.mod go.sum ./
COPY cmd/divbast-bazarr/ cmd/divbast-bazarr/
COPY internal/supervise/ internal/supervise/
COPY internal/probe/ internal/probe/
COPY internal/bazarrconfig/ internal/bazarrconfig/
COPY --from=deps /python-path /tmp/python-path
RUN python=$(cat /tmp/python-path) \
    && test -n "${python}" \
    && CGO_ENABLED=0 GOFLAGS=-mod=readonly GOTOOLCHAIN=local \
    go build -trimpath -ldflags "-s -w -X main.version=${BAZARR_VERSION} -X main.python=${python}" \
    -o /out/divbast-bazarr ./cmd/divbast-bazarr \
    && install -d /out/config

# The C.UTF-8 locale the image's LC_ALL names. DHI's runtime ships no
# locale at all, so without it setlocale refuses C.UTF-8 and every C
# program in the image falls back to ASCII: MediaInfo and unrar then
# cannot open a path, or an archive member, whose name is not ASCII. These
# are glibc's own data files, from the toolchain's libc-bin, and their
# format is the glibc that wrote them, so the build fails unless the
# toolchain's libc6 is the runtime's, version for version. They are data,
# not code: the libc6 that reads them is the runtime's, which its SBOM
# entry in /var/lib/dpkg/status.d already lists.
FROM toolchain AS locale
COPY --from=runtime /var/lib/dpkg/status.d/libc6 /tmp/runtime-libc6
SHELL ["/bin/bash", "-euo", "pipefail", "-c"]
RUN runtime="$(sed -n 's/^Version: //p' /tmp/runtime-libc6)" \
    && toolchain="$(dpkg-query --show --showformat='${Version}' libc6)" \
    && if [[ -z "${runtime}" || "${runtime}" != "${toolchain}" ]]; then \
        echo "ERROR: the runtime's libc6 is ${runtime:-unknown} and the toolchain's ${toolchain}: C.utf8 must come from the glibc that reads it, so move the runtime and toolchain images together" >&2; \
        exit 1; \
    fi \
    && install -d /out/usr/lib/locale \
    && cp -a /usr/lib/locale/C.utf8 /out/usr/lib/locale/C.utf8

FROM runtime
ARG BAZARR_VERSION

# Root-owned, and never written. The libraries the compiled packages link
# come with their entries in /var/lib/dpkg/status.d.
COPY --from=runtimelibs /out /
COPY --from=locale /out /
COPY --from=deps /app /app
COPY --from=app /package_info /package_info
COPY --from=probe /out/divbast-bazarr /usr/local/bin/divbast-bazarr
# unrar, FFmpeg and MediaInfo from divbast/native-tools, with the licence
# notices each carrier ships. MediaInfo's library is for Python's ctypes:
# Bazarr's knowit loads it from /usr/local/mediainfo/lib.
COPY --from=ghcr.io/divbast/unrar:latest@sha256:f034f5ea8abac232b005d437e84d6212e72b4c8ec1e197f4bb4c0ed766d7c327 --chmod=0755 /unrar /usr/local/bin/unrar
COPY --from=ghcr.io/divbast/ffmpeg:bazarr@sha256:31aa0854ee55c17e62dfd37471946232adcb32a37690bc3e5ec7fb8b8cf3e4e7 --chmod=0755 /bin/ffmpeg /bin/ffprobe /usr/local/bin/
COPY --from=ghcr.io/divbast/mediainfo:latest@sha256:b1285f7a109271c42909cb79c487a50db674413dd4936e097690fd7026e95a3b --chmod=0755 /bin/mediainfo /usr/local/bin/mediainfo
COPY --from=ghcr.io/divbast/mediainfo:latest@sha256:b1285f7a109271c42909cb79c487a50db674413dd4936e097690fd7026e95a3b /lib/ /usr/local/mediainfo/lib/
COPY --from=ghcr.io/divbast/unrar:latest@sha256:f034f5ea8abac232b005d437e84d6212e72b4c8ec1e197f4bb4c0ed766d7c327 /doc/unrar /usr/local/share/doc/unrar
COPY --from=ghcr.io/divbast/ffmpeg:bazarr@sha256:31aa0854ee55c17e62dfd37471946232adcb32a37690bc3e5ec7fb8b8cf3e4e7 /doc/ffmpeg /usr/local/share/doc/ffmpeg
COPY --from=ghcr.io/divbast/mediainfo:latest@sha256:b1285f7a109271c42909cb79c487a50db674413dd4936e097690fd7026e95a3b /doc/mediainfo /usr/local/share/doc/mediainfo
COPY --from=sbom /out/sbom.cdx.json /usr/local/share/divbast/sbom.cdx.json
# Bazarr's directory, empty and uid 65532's, and not a VOLUME: a new named
# volume mounted here takes its owner from it, so Bazarr can write to it.
COPY --from=probe --chown=65532:65532 /out/config /config

# The venv's tools first, then DHI's own PATH; UTF-8 for the app; no .pyc
# written at run time, on a read-only root, which the build compiled
# already; and each log line to the engine as it is written.
ENV PATH=/app/venv/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin \
    LC_ALL=C.UTF-8 \
    PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1

# The licences of what the image ships beyond its base, as each states
# them: this repository's and Bazarr's, GPL-3.0-only; the three tool
# carriers' SBOM components (unrar, FFmpeg, MediaInfo, MediaInfoLib,
# ZenLib, tinyxml2, int128, jni, tfsxml); and the metadata of each Python
# package, the venv's and Bazarr's libs/. A component or package whose
# entry names no SPDX licence is left out. The SBOM label is what ci's scan
# reads. Which file carries which licence is in each package's dist-info,
# and in /usr/local/share/doc for the tools.
LABEL org.opencontainers.image.source="https://github.com/divbast/bazarr-oci-image" \
    org.opencontainers.image.url="https://github.com/divbast/bazarr-oci-image" \
    org.opencontainers.image.title="Bazarr" \
    org.opencontainers.image.version="${BAZARR_VERSION}" \
    org.opencontainers.image.licenses="GPL-3.0-only AND GPL-3.0-or-later AND GPL-2.0-or-later AND LGPL-3.0-only AND LGPL-3.0-or-later AND LGPL-2.1-only AND (MPL-1.1 OR GPL-2.0-only OR LGPL-2.1-or-later) AND MPL-2.0 AND Apache-2.0 AND BSD-3-Clause AND BSD-2-Clause AND 0BSD AND MIT AND MIT-CMU AND ISC AND PSF-2.0 AND ZPL-2.1 AND Zlib AND LicenseRef-UnRAR" \
    io.github.divbast.scan.sboms="/usr/local/share/divbast/sbom.cdx.json"

EXPOSE 8080
# Exec form: the shell form would need /bin/sh, which the image lacks.
# --timeout must clear divbast-bazarr health's own budget of 4 s for its
# one exchange. A first start, migrations included, was healthy within
# 9 s; but where GitHub and jsDelivr never answer, Bazarr waits out its
# release and announcement checks before its web server starts, and a
# start took 158.5 s, so 180 s leaves room for that. Podman reads no
# HEALTHCHECK from an image published as an OCI index: its users pass the
# same array as --health-cmd, and the start period as
# --health-start-period.
HEALTHCHECK --interval=30s --timeout=10s --start-period=180s --retries=3 \
    CMD ["/usr/local/bin/divbast-bazarr", "health"]
USER 65532:65532
# PID 1 runs Bazarr's own launcher, bazarr.py, in a process group of its
# own, turns the engine's SIGTERM into the SIGINT Bazarr stops on, and
# collects every process that ends in the container.
ENTRYPOINT ["/usr/local/bin/divbast-bazarr", "serve"]
