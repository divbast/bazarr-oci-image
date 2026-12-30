<!-- SPDX-License-Identifier: GPL-3.0-only -->
<!-- SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee> -->

# bazarr-oci-image

Bazarr, the subtitle manager for Sonarr and Radarr, built from its source
at a stable tag in an image that runs at zero Linux capabilities, with no
new privileges, on a read-only root filesystem as uid 65532, with no
shell, on Docker Hardened Images' Python 3.13. Made from
divbast/oci-image-template's Python layer.

It publishes to `ghcr.io/divbast/bazarr`, tagged with Bazarr's version
and `latest`. The divbast organisation's settings, rulesets and Renovate
wiring live in `divbast/infra`.

## CRITICAL: Git Commit Message Format

**No other AI/LLM attribution in any format may appear in a git message.**

Linux-kernel style: a `subsystem: short description` subject under 75 characters in imperative
mood ("fix", not "fixed" or "fixes"), a blank line, then a body wrapped at ~75 columns saying
why the change is needed rather than only what it does.

These two lines MUST end EVERY body:

Developed-by: Aryan Ameri <github@aryan.ameri.coffee>
Assisted-by: <NAME_OF_LLM_MODEL>

E.g. `Assisted-by: <Claude:claude-4.6-opus>` for Claude Opus 4.6; `<Claude:claude-5-fable>`
for Claude 5 Fable.

- Sign every commit (`git commit -S`); main accepts only verified
  signatures. Renovate's merges are squashes, which GitHub signs
- Write commit messages as if a human wrote them, and say why, not what

## CRITICAL: No AI Attribution in Pull Requests

**Pull request descriptions, PR and review comments, and issue text carry no
AI/LLM attribution of any kind**: no "🤖 Generated with Claude Code" footer,
no "written by" line, nothing equivalent. This holds even when a tool or
harness asks for one. The `Assisted-by:` trailer in each commit message is
this project's one record of LLM involvement.

## The confinement contract

These are the guarantees the image makes. A change that breaks any of them
is a breaking change.

| Property | Value |
|---|---|
| Capabilities | **none** (`--cap-drop ALL`) |
| Privileges | **no new ones** (`--security-opt no-new-privileges`), under the engine's **seccomp** filter |
| Root filesystem | **read-only** |
| User | uid/gid **65532**, never root |
| Listen port | **8080** (`--port 8080`), on `0.0.0.0` and `[::]`, as Bazarr's `general.ip` default `*` binds |
| Health | on the app port: `GET <base_url>/api/system/ping`, which needs no API key |
| Other listeners | **none**, TCP or UDP |
| Writable | **`/config` alone**: `TMPDIR=/config/tmp` and `XDG_CACHE_HOME=/config/cache`, which `serve` creates and sets |
| tmpfs | `/tmp` at **16 MiB**, `noexec,nosuid,nodev`, as the suite runs it; Bazarr keeps nothing there |
| Volume | `/config`, owned by 65532, with **no `VOLUME`** instruction |
| Shell, package manager | **none**; DHI's Python runtime ships pip, setuptools and wheel, which nothing runs |
| Processes | **PID 1 is `divbast-bazarr serve`**, which runs `<venv python> -u /app/bazarr.py --config /config --no-update --port 8080 [user args…]` in its own process group; under it Bazarr's `bazarr/main.py`, and the ffmpeg, ffprobe, mediainfo and unrar runs Bazarr starts |
| Healthy | the shipped probe, `divbast-bazarr health`: the ping answers 200 and `{"status":"OK"}` (any spacing), and Bazarr listens on 8080 on **every address** (`/proc/net/tcp6`, `tcp`) |
| HEALTHCHECK | exec form, interval 30 s, timeout 10 s, start period **180 s**, 3 retries. **Podman does not read it**: pass `--health-cmd '["/usr/local/bin/divbast-bazarr","health"]'` and `--health-start-period 180s` |
| Stop | SIGTERM or SIGINT to PID 1 becomes **one SIGINT to the group**; a clean stop exits **0**; past **`StopBound`, 9 s**, PID 1 kills the group and exits **137** |

- **PID 1 runs upstream's launcher, and never restarts Bazarr itself.**
  `bazarr.py` starts `bazarr/main.py` and starts it again on the UI's
  Restart, through its restart file; PID 1 is not involved. Neither
  process stops on SIGTERM (the launcher has no handler, and the child
  catches it, closes its database and keeps running), so `serve` sends
  SIGINT, Bazarr's own stop, to the whole group, once. A stop PID 1
  began that ends with the launcher's 0 or 156 (Bazarr's `EXIT_INTERRUPT`,
  -100) exits 0. When the launcher ends on its own, PID 1 exits with its
  code: 0 after the UI's Shutdown, 150 for a child that ended
  unexpectedly. PID 1 reaps every orphan, and kills what is left of the
  group once the launcher ends
- **`serve` writes no Bazarr setting.** It checks `/config` is writable
  with a file only it can name, then, with access(2), each entry Bazarr
  writes that already exists (`config/`, `config/config.yaml`, `db/`,
  `db/bazarr.db` and its `-wal` and `-shm`, `log/`, `log/bazarr.log`,
  `backup/`, `cache/`, `restore/`, `tmp/`), writable and, for a folder,
  enterable, so that a carried-over `/config` whose top folder alone is
  65532's stops at once with one line, not in Bazarr's tracebacks at
  every restart. It creates `/config/tmp` and `/config/cache`, empties
  `/config/tmp` of what a killed run left, replaces any `TMPDIR` and
  `XDG_CACHE_HOME` in the environment, and passes every other variable
  on unchanged, the `POSTGRES_*` ones among them. The login stays
  upstream's default, none, which the README says plainly. Never add
  settings it writes
- **`NO_UPDATE` is never set.** Self-update is off by `--no-update` alone
  (argparse refuses the flag when `NO_UPDATE` is set), by `package_info`'s
  `UpdateMethod=docker`, and by the read-only `/app`. Bazarr still fetches
  its release list from GitHub at every start and every 3 h, and its
  announcements every 6 h; both have no setting, and the README lists
  them with the GA4 analytics, which `analytics.enabled` turns off. The
  suite resolves `api.github.com`, `github.com`, `cdn.jsdelivr.net`,
  `raw.githubusercontent.com` and `www.google-analytics.com` to loopback,
  so no test calls upstream
- **Health reads the base URL Bazarr reads.** `general.base_url` from
  `/config/config/config.yaml`, or from the folder
  `BAZARR_CONFIG_BASE_FILE_PATH` names, with `go.yaml.in/yaml/v4`, the
  one non-stdlib Go dependency. A base URL with no leading `/` is a
  `config:` line saying what to set: Bazarr itself stops on it, exit 150.
  Bazarr listening on one address alone, as a carried-over
  `general.ip: 127.0.0.1` makes it, is a `listen:` line saying to set it
  to `*`. The image sets the port, never the address
- **Nothing may add a shell or a package manager to the final image.**
  Bazarr runs `postprocessing_cmd` with `shell=False`, so a command must
  name a program: `/app/venv/bin/python3 /config/x.py …`, or a script
  whose first line is `#!/app/venv/bin/python3`. That is the README's to
  say, never a reason to add a shell

### Measured facts

Each was measured on the built image, under the contract's confinement:

- First start to healthy: 7.5 to 8.5 s on arm64 (the probe, from the
  start). The start period, 180 s, covers the start below where
  GitHub and jsDelivr never answer, 158.5 s
- Idle stops, spread across the launcher's 5 s poll of the stop file:
  0.2 to 5.0 s. `stop-jobs.patch` adds up to 2 s while jobs run. 9 s
  leaves 2 s for slower runners and 1 s under the engines' default 10 s,
  so the README asks for a stop timeout of at least 10 s
- A carried-over `config.yaml` naming port 6767: Bazarr listens on 8080,
  and nothing on 6767. `base_url: /bazarr/` works as `/bazarr`
- A `/config` that 65532 cannot write: exit 1 within 5 s, one line,
  `divbast-bazarr: /config is not writable by uid 65532: …`
- A `/config` that is 65532's while `config/`, `db/` and `log/` are uid
  911's: before, Bazarr exited 150 after about 5 s, with tracebacks;
  now exit 1 within 5 s, one line,
  `divbast-bazarr: /config/config cannot be written by uid 65532 …`
- `postprocessing_cmd` naming `/bin/sh`, or a `#!/bin/sh` script: Bazarr
  logs `[Errno 2] No such file or directory`; a `.py` with no first line,
  run directly: `[Errno 8] Exec format error`
- A start where GitHub and jsDelivr accept connections and never answer,
  as where outbound traffic is dropped: 158.5 s to healthy, since Bazarr
  waits out its release and announcement checks' timeouts, twice each,
  before its web server starts. On an `--internal` network, which
  refuses at once: 8.8 s. The HEALTHCHECK's start period is 180 s, and
  the README's Kubernetes startup probe allows 300 s

### The rules the build keeps

- **Every stage is a Docker Hardened Image, by digest**, verified by
  `divbast-verify-images` before anything builds, and every apt package a
  stage installs is DHI's: the toolchain stage deletes Debian's sources
  first. The packages are `apt.toml`'s roots, `name=version`, per stage;
  divbast/ci's `divbast-apt-lock` resolves them for amd64 and arm64 into
  `apt.lock.json`, every dependency at its exact build and with its
  `.deb`'s sha256, and each stage installs or downloads exactly that list
  with ci's `apt-locked`, from the build context `divbast-ci`. An exact
  `-dev` dependency whose older build the `-dev` image already has
  installed is a root beside it (libpq5 and postgresql-client-18 with
  libpq-dev, libssl3t64 with libssl-dev), or apt refuses the `-dev`
  package; libcurl4t64 is one for git, at the build that works with that
  libssl3t64, since apt takes the newest and never goes back. `just lint`
  runs `divbast-apt-lock -check`. libharfbuzz-dev cannot be installed
  (it needs GObject packages DHI does not build), so the `harfbuzz`
  stage downloads its `.deb` alone, as `nodeps`, and the toolchain takes
  its headers and link name
- **Bazarr is fetched by commit**, and the tag `v${BAZARR_VERSION}`,
  peeled, must still name it. Bazarr signs nothing. `BAZARR_VERSION` and
  `BAZARR_COMMIT` stay adjacent and in that order: Renovate's regex reads
  them so
- **Four patches, each with a fit check: three to Bazarr's own code,
  one to a bundled library's code.** The `fetch` stage applies, in this
  order:
  - `build/patches/main-wait.patch`: main.py waits, 5 s at most, for the
    waitress thread that writes the Restart or Shutdown file, else the
    launcher exits 150 in about 3 of 20 UI restarts;
  - `build/patches/stop-jobs.patch`: on SIGINT, stop the scheduler and
    the queue's pending jobs, and wait, 2 s at most, for running jobs
    before the database closes, else a stop during jobs can end in
    SQLite's C code, exit 150, the WAL left. Every error in the wait is
    caught and logged, so it can never make a stop worse than upstream's;
  - `build/patches/knowit-version.patch`, the bundled library's:
    `libs/knowit/providers/mediainfo.py` asks MediaInfoLib for its
    version through the handle pymediainfo opened, then frees it, not
    with no handle, which MediaInfoLib answers in one buffer shared
    between threads: else two first analyses at once, as the Sonarr and
    Radarr syncs at every start, failed in about 1 in 20 starts, and that
    file was stored with no embedded tracks;
  - `build/patches/config-hostname.patch`: `app/config.py` sets
    `general.hostname` back to a string after each validation, the
    start's and each save's (Dynaconf parses a default as TOML, and parses
    the whole `general` section again whenever one applies, as
    `anti_captcha_provider`'s, None, does at every validation), and
    `hostname` joins `str_keys`. Else a hostname that reads as a number,
    about 1 container hostname in 160 (`92976e276595` is `inf`), is
    stored as one, and every settings save is refused, 406. A lost number
    is restored to `platform.node()`, the default it came from.

  Before applying, the build checks what each assumes: `bazarr/main.py`
  still ends with `    webserver.start()` and `libs/waitress/task.py`
  still names its threads `waitress-N`; `app/jobs_queue.py` still has the
  `_run_job` thread target, `_queue_lock`, `jobs_pending_queue` and
  `jobs_running_queue`, and `app/scheduler.py` still has `aps_scheduler`
  and `get_running_tasks`; `app/config.py` still defaults the hostname to
  `platform.node()`; pymediainfo still opens each handle with
  `MediaInfo_New`; and `git apply --check` for each. A miss fails the
  build with a message naming the patch and what to check: whether
  upstream still needs it, then update or remove it. All four are in the SBOM as Bazarr's
  `pedigree.patches`, in order; `TestShutdownWaitPatched`,
  `TestStopJobsPatched`, `TestKnowitVersionPatched` and
  `TestConfigHostnamePatched` hold that the image runs them, and
  `TestStopDuringSync`, `TestConcurrentFirstAnalyses` and
  `TestHostnameStaysString` what each fixes. Bazarr is otherwise
  unchanged
- **`libs/` and `custom_libs/` ship as upstream has them, but five, and
  knowit's patch above.**
  `build/check-libs.sh` fails the build on any compiled file in them,
  before and after, once the build has deleted the stray macOS (Mach-O)
  libraries upstream's tree carries, which Linux never loads. certifi,
  dnspython, msgpack (built with `MSGPACK_PUREPYTHON=1`), oauthlib and
  soupsieve are replaced by
  `build/replace_libs.py` from `vendored.lock`, which the build exports
  from `uv.lock`'s dependency group `vendored`, after its own
  test, `build/test_replace_libs.py`, passes in the build. It removes
  every file of upstream's copy, fails when upstream's copy is already as
  new as the pin, and fails unless every requirement the packages in
  `libs/` make of it is met. `direct_url.json` goes from each `.dist-info`
  so each matches the PyPI release. `TestVendoredLibsPatched` holds what
  imports
- **The compiled Python packages** (lxml, numpy, Pillow,
  webrtcvad-wheels, psycopg2, built from source, not psycopg2-binary)
  build offline with `--no-build-isolation --check-build-dependencies`,
  against DHI's libraries, which the `runtimelibs` stage brings into the
  runtime with their `status.d` entries. Every `.so` must pass
  `check-elf`, call `__stack_chk_fail` (numpy's
  `_operand_flag_tests` alone is let off, and the build fails once it is
  gone), and each package must use FORTIFY's checked calls. Pillow must
  have every codec. The venv holds no pip and passes `pip check`, as
  `python/pip_check.py` judges it: a missing package passes only when
  `pyproject.toml`'s `override-dependencies` drops it, from
  `python/sources.toml`'s `drop`; any other answer of pip's fails
- **Every module of every package in the venv imports**:
  `test/acceptance/imports` lists each distribution's top-level modules
  from its RECORD and imports each in the image, under `-I` and no `-O`,
  as Bazarr runs. A module that cannot import is never listed away: leave
  the package out (`leave_out`, for one of upstream's the image cannot
  use) or drop it (`drop`, for one another requires and nothing imports),
  each with its reason
- **The native tools come from divbast/native-tools, by digest.**
  `ghcr.io/divbast/ffmpeg:bazarr`, `ghcr.io/divbast/mediainfo:latest`
  and `ghcr.io/divbast/unrar:latest`, each `tag@sha256:digest`, in every
  `COPY --from=` that names it, the sbom stage's included: one digest per
  carrier. `divbast-verify-images` checks each digest's attestation by
  native-tools' `build.yml` on main, and Renovate's dockerfile manager
  moves it. A carrier's tool is never built here: a
  change to how one is built is a change there. ffmpeg and ffprobe sit
  together in `/usr/local/bin`, `libmediainfo.so.0` in
  `/usr/local/mediainfo/lib`, where knowit's ctypes finds it, and each
  carrier's notices in `/usr/local/share/doc/<tool>`
- **The SBOM is written from the carriers' records and the ARGs.** The
  sbom stage takes each carrier's components as written, adding only a
  `path` property, fails on a component with neither a CPE nor a purl or
  with no path here, and adds Bazarr with its commit and all four
  patches. The label is `io.github.divbast.scan.sboms`
- **The `C.UTF-8` locale is the toolchain's**, and the build fails unless
  the toolchain's libc6 is the runtime's, version for version: move the
  runtime and `-dev` images together
- **hadolint forgets a stage's `SHELL` when an `ARG` or `COPY` comes
  between it and the `RUN`**: each stage puts `SHELL` right before its
  first `RUN`

## Python 3.13, and Node's major

- **Python stays on 3.13** until a stable Bazarr supports a newer one:
  `bazarr.py`'s start-up check warns on any Python past its limit. The
  `DHI Python` rule in `renovate.json` holds both images with
  `allowedVersions` `/^3\.13\./`. **A range such as `<3.14` does not
  work**: docker versioning reads no ranges, so Renovate falls back to
  npm's rules, where `3.13.18-debian13` is a pre-release, which no range
  takes, and every Python update is held. `upstream`'s
  `TestPythonWithinBazarrLimit` reads the limit from `bazarr.py` at
  `BAZARR_COMMIT` and fails when the runtime is newer. To lift it, once
  a stable Bazarr raises the limit: change the rule's expression and its
  description to the new minor in one commit; Renovate then proposes both
  images, in one PR, and `divbast-pins` regenerates the locks for that
  Python. Check the compiled packages' pins support it first
- **Node stays on the major `frontend/.nvmrc` names**, 24 at v1.6.3. The
  rule on `dhi.io/node` holds it with `/^24\./`, and `TestNvmrcMajor`
  reads `.nvmrc` at the pinned commit and fails when the frontend stage's
  major differs. When a Bazarr bump moves `.nvmrc`, that PR goes red on
  `TestNvmrcMajor`: change the rule to the new major, let Renovate propose
  the image, and take both together

## Python dependencies

- **The image's Python packages are a uv project**: `pyproject.toml` and
  `uv.lock` at the root. **divbast/ci's `divbast-pins`**, run with
  `go run ./cmd/divbast-ci-checkout` and then
  `go -C .ci run ./cmd/divbast-pins -C ..`, writes `pyproject.toml` from
  `python/sources.toml` and the Containerfile's DHI Python, has uv
  resolve it into `uv.lock`, and sets `ty.toml`'s `python-version`. The
  group `build` is what each source release `uv.lock` takes, of the
  app's set and `vendored`'s (a package with no pure wheel), asks for in
  its `[build-system]` requires, read from the
  release, checked by its sha256 and never run, markers judged for the
  image's Linux CPython, each backend's asks and `build`'s met together
  in one range, and asks no release meets together an error naming both;
  it locks again until that group stays. It writes every file or none.
  `just lint` runs it with `-check`, built by `just ci-tools` as
  `.ci/bin/divbast-pins`, which fetches Bazarr's `requirements.txt` and
  the committed lock's source releases and diffs `pyproject.toml` and
  `ty.toml`, then runs `uv lock --check --offline`
- **`python/sources.toml`** is read strictly by divbast/ci's
  `divbast-pins`, and holds, each key required:
  - `requirements`: Bazarr's `requirements.txt` at `${BAZARR_COMMIT}`.
    Its per-line `--only-binary=Pillow` is dropped: Pillow is built from
    source;
  - `extra`: `psycopg2>=2.9.5`, for upstream's `psycopg2-binary` in
    `postgres-requirements.txt`, which `TestPostgresRequirement` holds;
  - `leave_out` and `drop`, empty now, each entry with its reason. A
    `leave_out` upstream no longer names, a `drop` nothing requires any
    more, and a `drop` the project names itself each fail the command;
  - `build`: what the group `build` needs that no source release's
    `[build-system]` names, each with a comment saying why: ninja, which
    meson-python runs as a program; packaging, for `replace_libs.py`;
    and pybind11's lower bound, for Renovate's pep621 manager, since
    Pillow names it with no version. Cython, meson-python and
    setuptools, and their bounds, come from the source releases;
  - `vendored`: the five releases that replace Bazarr's copies in `libs/`,
    the group `vendored`. Each lower bound is the version of the copy in
    `libs/`, which `replace_libs.py` requires the release to be newer
    than. What `libs/` asks of one is written as its range. An entry goes
    when upstream's copy is as new as the release (urllib3, at 1.6.3)
- **Every entry `python/sources.toml` adds has a version range**:
  Renovate's pep621 manager skips a dependency with none
  (`unspecified-version`), which then moves only by lock file
  maintenance. Upstream's own unversioned `setuptools` is the one left,
  and it moves with the build group's
- **The deps stage** copies uv in by digest and exports the app's set,
  the build group and the vendored group from `uv.lock`, offline. pip
  downloads each by its sha256s: the build group as wheels, into the
  build venv; then the app's set and the vendored releases, pure wheels
  or source releases, whose metadata pip reads through the build venv's
  backends with the network on. Everything after runs with no network
- **lxml's Cython follows lxml**: each lxml release names the Cython
  range its build needs, and `--check-build-dependencies` fails a
  mismatch; divbast-pins writes that range into the group `build`, and
  every pep621 PR and lock file maintenance runs it, so the PR that
  moves lxml moves Cython too

## Dependency updates

Renovate, through divbast/ci's `renovate.yml`, opens a PR for each new
input and adds it to main's merge queue once every check passes, while
`BAZARR_AUTOMERGE` is `enabled`. The queue tests it on top of main and
merges it with a squash; Renovate rebases it only when it conflicts with
main, and a PR that fails in the queue is marked red until its next commit:

- Bazarr's GitHub releases, stable only (`ignoreUnstable`, a versioning
  that reads `-beta.N` as a pre-release), with the commit;
- the three carriers' digests;
- Bazarr's releases run divbast-pins as a post-upgrade task, so
  `pyproject.toml` and `uv.lock` move in the same PR;
- each package in `uv.lock`, by Renovate's pep621 manager, within
  `pyproject.toml`'s ranges (`in-range-only`), and never a range; lock
  file maintenance on the org preset's schedule; no `exclude-newer`
  holds a resolve, so uv takes the newest release; each runs divbast-pins as a
  post-upgrade task, so the build group follows the source releases the
  lock moves to;
- the DHI images, the Python runtime and `-dev` in one group, which
  also runs divbast-pins, so `pyproject.toml`, `uv.lock` and
  `ty.toml`'s `python-version` follow the image's Python, with
  mise.toml's `core:python`, held to 3.13 with the images, and
  the build stages' DHI packages in another, `DHI build packages`, from
  divbast/renovate-config's manager over `apt.toml`; libpq-dev and libpq5
  stay below 19, with TestPostgres's PostgreSQL;
- DHI's index date in `apt.toml`, at most daily. Every change to
  `apt.toml`, this and the images' included, runs
  `go run ./cmd/divbast-ci-checkout` and
  `go -C .ci run ./cmd/divbast-apt-lock -C ..`, so `apt.lock.json` moves
  in the same PR. `cmd/divbast-ci-checkout/main.go` is a byte-for-byte
  copy of ci's, which `go-lint` checks;
- divbast/ci's pins in the workflows. That PR runs divbast-pins too, so
  the generated files follow a new divbast-pins in the same PR, and
  `go mod tidy` and `go -C test mod tidy`, so the root module follows
  ci's `supervise` and the test module ci's harness;
- the root `go.mod`, its modules and its `go` line. That PR runs
  `go run ./cmd/divbast-ci-checkout`, then `go mod tidy` and
  `go -C test mod tidy`; a major runs none of them, and a person makes it.

A PR above that runs divbast-pins runs `go run ./cmd/divbast-ci-checkout`
and then `go -C .ci run ./cmd/divbast-pins -C ..`, which ci's
`RENOVATE_ALLOWED_COMMANDS` allows, with Go, Python and uv installed.

**A Renovate change is proven by a local-platform lookup**, ci's pinned
Renovate image, `RENOVATE_PLATFORM=local`, `--dry-run=lookup`, with this
presets from the branch inlined, since a preset is read from the default
branch: RED before the change, GREEN after.

## The acceptance suite and its fixtures

- **The suite is Go, on divbast/ci's harness**, in `test/acceptance`,
  one topic per file, in the `test` module of its own (below). Every container runs under
  `harness.Contract("16m")`, the exact confinement the contract claims,
  and the API key Bazarr makes is hidden from all output through
  `redacting`. It covers the contract, startup and versions, the CA
  store, the web UI, `/config` refusals and a carried-over config, the
  lifecycle (`docker stop` 20 times across the poll cycle, the UI's
  Restart and Shutdown, a stop during a sync, no writes outside
  `/config`), the tools, the embedded subtitles, subsync with webrtcvad
  and with auditok, concurrent first analyses, RAR and 7z archives, a
  `.strm` over HTTPS, PostgreSQL (its official image, from
  `test/acceptance/testdata/images.Dockerfile`), a hostname that reads as
  a number, and Sonarr and Radarr through a fake that answers the calls
  Bazarr makes, each pinned to its method
- **`upstream`** runs at lint time, not against an image: it reads
  `frontend/.nvmrc`, `bazarr.py` and `postgres-requirements.txt` from
  GitHub at `BAZARR_COMMIT`
- **The media fixtures are committed**, in `test/fixtures/media`, made by
  `just fixtures` in `test/fixtures/Containerfile`'s build, never on the
  host; `subs.rar` alone is made by hand, as
  `test/fixtures/make-fixtures.sh` says. **Renovate proposes nothing for
  `test/fixtures/`**: a disabled packageRule over `test/fixtures/**`,
  since its pins are the record of what made the committed files, and
  nothing in CI builds that Containerfile. It is a packageRule, not an
  `ignorePaths` entry, so Renovate still reads the file and lists its
  pins. A change to it moves only with a `just
  fixtures` run, by hand

## Where the shared parts live

- **divbast/ci**, checked out by `just setup` into `.ci/` at the one commit
  every workflow pins: the reusable workflows, the recipes the justfile
  imports, the Go tools in `.ci/bin/` (`divbast-verify-images`,
  `divbast-scan`, `divbast-testcount` and the rest), the acceptance
  `harness` and the `contract` suite, `divbast-pins`, and
  `go/golangci.yml`
- **divbast/native-tools**, the ffmpeg, mediainfo and unrar carriers
- **divbast/renovate-config**, the presets `renovate.json` extends, beside
  this repository's own managers and rules
- **divbast/infra**, the repository's settings, rulesets, `renovate`
  environment, `BAZARR_AUTOMERGE`, and the DHI login

## Key commands

- `just setup`: divbast/ci into `.ci/`, then the toolchain from `mise.toml`
- `just build`: the image, `localhost/bazarr:dev`. It does not verify the
  images it builds from; `just ci-tools && .ci/bin/divbast-verify-images`
  does, with `DHI_USERNAME` and `DHI_TOKEN` set
- `just acceptance`, `just test`: the suite, under `ENGINE`, through
  `divbast-testcount`. One test:
  `ENGINE=docker IMAGE=localhost/bazarr:dev mise exec -- go -C test test
  -run TestDockerStop ./acceptance/`
- `just lint`: every lint gate, both Go modules, `upstream`, ruff and ty
  over the Python helpers, and, in `app-lint`,
  `.ci/bin/divbast-pins -C . -check`. Needs the network, and Docker
  logged in to dhi.io, for `docker build --check`
- `just fixtures`: the media fixtures again, by hand
- `just archive`, `just scan`: the image as an OCI archive, then
  `divbast-scan` over it and the published `:latest`
- **`openvex.json`** holds the two scan findings the image argues are
  not reachable, each `not_affected` and pinned to the exact version it
  was argued for: python-jose 3.5.0 (GHSA-3qf3-8w2g-rqmx), whose HMAC
  path needs a token algorithm `oidc.py`'s RS/ES-only allowlist and
  `algorithms=[alg]` never allow, and ecdsa 0.19.2 (GHSA-wj6h-64fc-37mp),
  of which only signature verification is used. Neither has a fix.
  Remove a statement once Bazarr no longer ships that library, and look
  at it again when the version moves. No build guard checks the
  allowlist
- `go -C .ci run ./cmd/divbast-pins -C ..`: `pyproject.toml` and
  `uv.lock` from `python/sources.toml`
- `go -C .ci run ./cmd/divbast-apt-lock -C ..`, with `DHI_USERNAME` and
  `DHI_TOKEN` set and Docker running: `apt.lock.json` from `apt.toml`
- `just ci`: every gate, locally. Run this before committing

## Code quality

- All linter gates are enforced as errors. Any suppression needs a
  justification beside it
- **Go is modern and idiomatic**, under ci's `go/golangci.yml`, on the
  standard library, `go.yaml.in/yaml/v4` and divbast/ci's `supervise`
  alone, but for `github.com/BurntSushi/toml`, with which the tests read
  `python/sources.toml` and `uv.lock`.
- **Two Go modules.** The root module is the image's own code,
  `cmd/divbast-ci-checkout` and `upstream`. It imports **one package of
  divbast/ci's, `supervise`**, and replaces divbast/ci with `./.ci`; the
  Containerfile copies ci's `go.mod` and `supervise/` there, and nothing
  else of ci, so any other package of ci's fails the build.
  `cmd/divbast-ci-checkout` **never imports divbast/ci**: Renovate, whose
  clone has no `.ci`, runs it to get one. `test/go.mod` is the acceptance
  suite's: it replaces divbast/ci with `../.ci` and the root module with
  `../`. `renovate.json` lists `test/go.mod` in `ignorePaths` (the
  presets' list restated), and after each Go update of the root module,
  and each move of ci's pin, runs `go run ./cmd/divbast-ci-checkout`, then
  `go mod tidy` and, last, `go -C test mod tidy`, which brings the test
  module up to the root's versions; Renovate's own `go get` and
  `go mod tidy` are skipped (`skipArtifactsUpdate`), as they cannot run
  without `.ci`. All other code that imports divbast/ci goes under
  `test/`; a test that needs no `.ci` and imports a module the root must
  keep updated stays in the root module, as `upstream` does for toml.
  divbast/ci's `go-lint`, `go-test` and `acceptance` recipes run in
  `test/` themselves.
- A check inside a Containerfile stage stays bash, under ShellCheck and
  shfmt; a Python helper is under ruff and ty: `build/replace_libs.py`
  with its own unittest run in the build, `python/pip_check.py` with
  `python/pipcheck_test.go`, and the import test's script with its Go
  tests
- A test that has never failed proves nothing: when adding one, break what
  it guards and watch it fail
- REUSE-compliant SPDX headers on every file. This repository is
  **GPL-3.0-only**; the image's licences label lists what it ships:
  Bazarr's, every Python package's that names an SPDX licence, the
  carriers' components' and divbast/ci's `supervise`, BSD-2-Clause
