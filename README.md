<!-- SPDX-License-Identifier: GPL-3.0-only -->
<!-- SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee> -->

# bazarr-oci-image

[Bazarr](https://github.com/morpheus65535/bazarr), which finds and
manages subtitles for the shows and films in Sonarr and Radarr, in an
image that runs at zero Linux capabilities, with no new privileges, on a
read-only root filesystem as a non-root user, with no shell in it. It is
built from Bazarr's source, and goes through divbast/ci's shared
pipeline: lint, a build for amd64 and arm64, the confinement contract
and its own acceptance suite under Docker and rootless Podman, an image
scan, and a daily publish. [Publishing](#publishing) says where, and
under which tags.

The image follows Bazarr's stable releases only. Bazarr publishes a beta
nearly every day; the image takes none of them.

## Base

The image is a Bazarr stable release, built from source: the version and
commit the Containerfile's `BAZARR_VERSION` and `BAZARR_COMMIT` name. It
runs on Docker Hardened Images'
[`python`](https://hub.docker.com/hardened-images/catalog) for Debian
13, Python 3.13, with no shell and no package manager. That image ships
pip, setuptools and wheel beside Python, and this one keeps them: nothing
here runs them. Every stage of the build is a Docker Hardened Image too,
and CI refuses to build until Docker's signature on each is verified.
Every package the build stages install comes from Docker Hardened Images'
own Debian repository alone.

- `fetch` checks out Bazarr's commit, and checks that the release's tag
  still names it. Bazarr signs neither its tags nor its commits, so the
  commit is the whole check. It applies the image's two changes to
  Bazarr's own code, as [What the image changes](#what-the-image-changes)
  says, and writes the `VERSION` file Bazarr's own release carries.
- `frontend` builds Bazarr's web UI from its source, on Docker Hardened
  Images' Node, of the major Bazarr's `frontend/.nvmrc` names. `npm ci`
  installs only what Bazarr's lockfile names, and runs no package's
  install script.
- `deps` builds the Python packages Bazarr's requirements name and does
  not carry itself: numpy, lxml, Pillow, webrtcvad-wheels and psycopg2,
  each from source, against the image's own libraries, and setuptools.
  The set is a uv project, `pyproject.toml`, resolved into `uv.lock`.
  pip fetches each file the lock names and checks it against the lock's
  sha256; then, with no network, the packages are built and installed
  into a venv of their own, with no pip in it, and `pip check` holds each
  to what it requires. Every compiled extension is built
  position-independent, bound at load, with a read-only relocation table,
  a stack protector and FORTIFY_SOURCE, and the build checks each of
  these.
- `runtimelibs` adds the system libraries those packages need beyond the
  base's own, such as libxml2 for lxml, the image libraries for Pillow
  and libpq for psycopg2: each a pinned package from Docker Hardened
  Images' repository, with its entry in `/var/lib/dpkg/status.d`, where
  the scan reads it.
- `locale` adds glibc's `C.UTF-8` locale, which the image's `LC_ALL`
  names, so that MediaInfo and unrar can open files whose names are not
  ASCII.
- unrar, FFmpeg and MediaInfo are not built here: the final image copies
  them, with their licence notices, from the carriers of
  [divbast/native-tools](https://github.com/divbast/native-tools), by
  digest. ci verifies each digest's attestation before the image builds.
  [Tools in the image](#tools-in-the-image) lists them.
- `sbom` writes an SBOM of those tools and of Bazarr itself, which the
  scan reads: see [The scan](#the-scan).
- `probe` builds `divbast-bazarr`, the image's own command, a static Go
  binary.

## Container Features

| Property | Value |
|---|---|
| Capabilities | none (`--cap-drop ALL`) |
| Privileges | no new ones (`--security-opt no-new-privileges`), under the engine's seccomp filter |
| Root filesystem | read-only |
| User | uid/gid 65532 (`nonroot`) |
| Port | 8080 (the web UI and the API), on IPv4 and IPv6, and nothing else listens |
| Writable | `/config` alone, which you mount; Bazarr's temporary files (`TMPDIR`) and its libraries' caches (`XDG_CACHE_HOME`) go there too, in `/config/tmp` and `/config/cache` |
| tmpfs | `/tmp`, which nothing can run from (`--tmpfs /tmp:size=16m,noexec,nosuid,nodev`), as the image is tested; Bazarr keeps nothing there |
| Volume | `/config`, owned by 65532, with no `VOLUME` instruction; and your media |
| Processes | PID 1, `divbast-bazarr`; under it Bazarr's own launcher, `bazarr.py`, and under that Bazarr itself, which runs ffmpeg, ffprobe, mediainfo and unrar |
| Shell in image | none |
| Package manager | none |
| Outbound network | what you set up in Bazarr, and three things Bazarr does on its own: see [Outbound connections](#outbound-connections) |
| Healthy | the shipped probe: Bazarr's `/api/system/ping` answers `{"status": "OK"}`, and Bazarr listens on 8080 on every address |
| Start period | 180 s; a first start, its database made, was healthy within about 9 s, and within about 160 s where GitHub and jsDelivr never answer |
| Stop | within 9 s of the engine's stop, exit 0; see [Stopping](#stopping) |

## Running

Pull `ghcr.io/divbast/bazarr:latest`, which follows Bazarr's newest
stable release; a version tag, such as `:1.6.2`, pins one, once the
image is published, as [Publishing](#publishing) says. To build it
yourself: `docker login dhi.io`, since every image the build starts from
is Docker Hardened, then `just setup`, then `ENGINE=podman just build`,
which tags it `localhost/bazarr:dev`.

Bazarr writes the subtitles it finds beside each video, so it must see
your media at the same paths Sonarr and Radarr see them, and be able to
write there. The examples mount it at `/media`.

### Podman

```bash
podman run -d --name bazarr \
  --cap-drop ALL --read-only --read-only-tmpfs=false \
  --security-opt no-new-privileges \
  --user 65532:65532 \
  --tmpfs /tmp:size=16m,noexec,nosuid,nodev \
  -v bazarr-config:/config \
  -v /srv/media:/media \
  -p 127.0.0.1:8080:8080 \
  --health-cmd '["/usr/local/bin/divbast-bazarr","health"]' \
  --health-start-period 180s \
  ghcr.io/divbast/bazarr:latest
```

`--read-only-tmpfs=false`, `--health-cmd` and `--health-start-period`
are Podman's alone. Without the first, Podman mounts writable tmpfs of
its own at `/run`, `/var/tmp` and elsewhere beside the read-only root.
Without the second, Podman never runs the image's health check, as
[Health](#health) says, and without the third it counts a failed check
from the first second. `/srv/media` must be writable by 65532.

As a Quadlet, in `~/.config/containers/systemd/bazarr.container`:

```ini
[Container]
Image=ghcr.io/divbast/bazarr:latest
User=65532
Group=65532
DropCapability=ALL
NoNewPrivileges=true
ReadOnly=true
ReadOnlyTmpfs=false
Tmpfs=/tmp:size=16m,noexec,nosuid,nodev
Volume=bazarr-config:/config
Volume=/srv/media:/media
PublishPort=127.0.0.1:8080:8080
HealthCmd=["/usr/local/bin/divbast-bazarr","health"]
HealthStartPeriod=180s

[Install]
WantedBy=default.target
```

### Docker and Compose

Docker takes the Podman command without `--read-only-tmpfs=false`,
`--health-cmd` and `--health-start-period`, and runs the image's
`HEALTHCHECK` itself, start period included; so does Compose:

```bash
docker run -d --name bazarr \
  --cap-drop ALL --read-only \
  --security-opt no-new-privileges \
  --user 65532:65532 \
  --tmpfs /tmp:size=16m,noexec,nosuid,nodev \
  -v bazarr-config:/config \
  -v /srv/media:/media \
  -p 127.0.0.1:8080:8080 \
  ghcr.io/divbast/bazarr:latest
```

With Compose:

```yaml
services:
  bazarr:
    image: ghcr.io/divbast/bazarr:latest
    user: "65532:65532"
    read_only: true
    cap_drop: [ALL]
    security_opt: ["no-new-privileges:true"]
    tmpfs:
      - /tmp:size=16m,noexec,nosuid,nodev
    volumes:
      - bazarr-config:/config
      - /srv/media:/media
    ports:
      - "127.0.0.1:8080:8080"
volumes:
  bazarr-config:
```

A bind mount such as `/srv/media` must be writable by 65532:
`chown -R 65532:65532 /srv/media` as root.

### Kubernetes

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: bazarr
spec:
  replicas: 1
  strategy:
    type: Recreate
  selector:
    matchLabels: {app: bazarr}
  template:
    metadata:
      labels: {app: bazarr}
    spec:
      securityContext:
        runAsUser: 65532
        runAsGroup: 65532
        runAsNonRoot: true
        fsGroup: 65532
        fsGroupChangePolicy: OnRootMismatch
        seccompProfile: {type: RuntimeDefault}
      containers:
        - name: bazarr
          image: ghcr.io/divbast/bazarr:latest
          ports:
            - {name: http, containerPort: 8080}
          securityContext:
            readOnlyRootFilesystem: true
            allowPrivilegeEscalation: false
            capabilities: {drop: [ALL]}
          volumeMounts:
            - {name: config, mountPath: /config}
            - {name: media, mountPath: /media}
            - {name: tmp, mountPath: /tmp}
          startupProbe:
            exec:
              command: ["/usr/local/bin/divbast-bazarr", "health"]
            failureThreshold: 150
            periodSeconds: 2
            timeoutSeconds: 10
          livenessProbe:
            exec:
              command: ["/usr/local/bin/divbast-bazarr", "health"]
            periodSeconds: 30
            timeoutSeconds: 10
      volumes:
        - name: config
          persistentVolumeClaim: {claimName: bazarr-config}
        - name: media
          persistentVolumeClaim: {claimName: media}
        - name: tmp
          emptyDir: {medium: Memory, sizeLimit: 16Mi}
---
apiVersion: v1
kind: Service
metadata:
  name: bazarr
spec:
  selector: {app: bazarr}
  ports:
    - {name: http, port: 8080, targetPort: http}
```

- `fsGroup` gives the volumes to group 65532, which the image runs as, so
  Bazarr can write them.
- One replica, and `Recreate`: two Bazarr processes must never share
  `/config`.
- The probes run the image's own health check, which reads Bazarr's base
  URL from its settings, so they keep working when you set one.
- The startup probe allows 300 s (150 tries, 2 s apart). Bazarr's
  start-up release and announcement checks wait out their timeouts when
  outbound traffic is dropped, so a slow first readiness in such a
  network is expected: with GitHub and jsDelivr never answering, a
  start took about 160 s to be healthy, against about 9 s otherwise.
- An `emptyDir` cannot be mounted `noexec`, as the `--tmpfs` above is.
- Kubernetes gives a pod 30 s to stop by default, which is enough; see
  [Stopping](#stopping).

### First start

Bazarr serves its web UI and API on 8080. On an empty `/config`, Bazarr
makes its settings, its database and its API key, and is healthy within
seconds. Then connect it to Sonarr and Radarr in Settings, Sonarr and
Settings, Radarr, and choose subtitle providers and languages.

**Bazarr has no login until you set one.** Until you set one, in
Settings, General, Security, Authentication, anyone who can reach port
8080 can use Bazarr, and read its API key there, which gives full use of
Bazarr's API. The commands above publish the port on the host's loopback
alone: open `http://127.0.0.1:8080` there first, set a login, and only
then publish the port beyond the host, or put Bazarr behind your reverse
proxy.

### `/config`

The image carries an empty `/config` owned by 65532, and declares no
`VOLUME`. A new named volume takes its owner from it on first mount, so
`-v bazarr-config:/config` just works. Bazarr keeps everything it writes
there: its settings in `/config/config/config.yaml`, its database in
`/config/db`, its logs in `/config/log`, and its backups. Its temporary
files go in `/config/tmp`, which the image empties at each start.

- A `/config` that 65532 cannot write, such as a bind mount root made, or
  a directory another image left owned by its own user, stops the start
  at once, exit 1, with one line:
  `divbast-bazarr: /config is not writable by uid 65532: …`. Give the
  directory, and everything in it, to 65532 instead of running the image
  as root: `chown -R 65532:65532 <dir>` as root, or under rootless Podman
  `podman unshare chown -R 65532:65532 <dir>`. For a Podman bind mount,
  `:U` does the same at start: `-v ./config:/config:U`.
- A `/config` that 65532 can write, but where Bazarr's own files and
  folders, such as `config/`, `db/` and `log/`, are another user's, as
  when only the top folder was given to 65532, stops the start at once
  in the same way, exit 1, with one line naming the first of them that
  65532 cannot write. Give the directory and everything in it to 65532,
  as above.
- On an SELinux host, such as Fedora or RHEL, a bind mount also needs
  Podman to relabel it: add `:Z`, as in `-v ./config:/config:U,Z`.
- With no mount at all, the read-only root refuses the check, and the
  start stops at once in the same way. Nothing would have been kept.

### Coming from another install

Stop the old Bazarr, and keep a copy of its configuration folder, the one
that holds `config/`, `db/` and `log/`. Give it to 65532, as above, and
mount it at `/config`. Bazarr keeps its settings, its database, its
API key and its connections to Sonarr and Radarr: check that the
addresses it has for them reach them from inside the container.

- The image sets the port: Bazarr listens on 8080 whatever port the old
  settings name, such as Bazarr's own 6767.
- The address comes from the old settings. Bazarr's own default, `*`,
  listens on every address. Settings that say `127.0.0.1` keep Bazarr on
  the container's loopback, where nothing outside reaches it: the health
  check then fails with a line saying so, and what to change. Set
  `general.ip` in `config.yaml`, or Settings, General, Host, Address, to
  `*`, and restart the container.
- A base URL must begin with a slash: `/bazarr`, not `bazarr`. Bazarr
  stops at its start on one that does not, and the container exits 150;
  the health check, run on that `/config`, says what to set. A slash at
  its end does no harm.

## Configuration

Bazarr reads its settings from `/config/config/config.yaml`, which its
web UI writes. The image writes none of them. It runs Bazarr as
`bazarr.py --config /config --no-update --port 8080`, and any argument
you give after the image's command goes on to Bazarr.

### Outbound connections

Beyond the Sonarr, Radarr, subtitle providers and other services you set
up, Bazarr makes three connections of its own:

- **Analytics, on by default.** Each time Bazarr downloads, upgrades or
  uploads a subtitle, it sends Google Analytics the provider, what it
  did, and the language; and each time a provider makes Bazarr wait, the
  provider and the error. With them go the versions of Bazarr, Python,
  Sonarr, Radarr and the system, and a random ID Bazarr keeps in
  `/config/config/analytics_visitor_id.txt`. Turn it off in Settings,
  General, Analytics, Enable, which writes `analytics.enabled: false` in
  `config.yaml`.
- **The list of Bazarr's releases**, from
  `https://api.github.com/repos/morpheus65535/Bazarr/releases`, at every
  start and every 3 hours, which Bazarr's System pages show. The image
  never updates Bazarr from inside: a new release arrives as a new image.
- **Bazarr's announcements**, from `cdn.jsdelivr.net`, or
  `raw.githubusercontent.com` when that fails, at every start and every 6
  hours, which the web UI shows.

The last two have no setting to turn them off. They send nothing of your
settings or your media; the servers see your address.

### PostgreSQL

Bazarr keeps its data in SQLite in `/config/db` unless you give it a
PostgreSQL database, by these environment variables, which Bazarr reads
itself: `POSTGRES_ENABLED=true`, `POSTGRES_HOST`, `POSTGRES_PORT`,
`POSTGRES_DATABASE`, `POSTGRES_USERNAME` and `POSTGRES_PASSWORD`. Bazarr
makes its tables on first start. Keep the password off the command
line: give the variables in a file, with `--env-file` or Compose's
`env_file`.

### Post-processing

Bazarr can run a command after each subtitle it saves: the Custom
Post-Processing command in its subtitle settings, saved as
`postprocessing_cmd`. Bazarr runs it with no shell, and the image has
none: the command's first word must be a program, which Bazarr starts
with the rest as its arguments.

- A Python script works when the command names the image's Python first,
  such as `/app/venv/bin/python3 /config/scripts/hook.py {{subtitles}}`,
  or when the script's first line is `#!/app/venv/bin/python3` and it is
  executable (`chmod +x`).
- A shell script fails, since there is no `/bin/sh`: Bazarr logs `No such
  file or directory: '/bin/sh'`, or names the script. So does anything
  that needs a shell, such as `&&`, `|` or `>`.

Keep scripts under `/config`, which is the one place in the image you
can write.

### Restart and Shutdown

Bazarr's own Restart, in the menu in the web UI's header, starts Bazarr
again inside the container, which keeps running. Its Shutdown ends the
container, with exit 0: an engine restart policy of `on-failure` leaves
it stopped, and `always` or `unless-stopped` starts it again.

### Stopping

A stop from the engine (SIGTERM) becomes one SIGINT to Bazarr, which is
how Bazarr stops cleanly. Bazarr then lets jobs that are running end,
for 2 seconds at most, closes its database and web server, and exits. Its
launcher looks every 5 seconds for the file that says Bazarr stopped, so
a stop takes up to about 7 seconds; idle stops took from 0.2 to 5
seconds. The container then exits 0. A stop in the first seconds of a
start, before Bazarr is ready to stop cleanly, ends with exit 150, as
Bazarr does when it runs outside a container.

If Bazarr has not ended 9 seconds after the SIGINT, the image ends it,
and exits 137, with the line `divbast-bazarr: bazarr did not stop within
9s`. Docker's default stop timeout is 10 seconds, and so is Podman's,
which leaves room for that. Never give a stop less than 10 seconds:
`docker stop -t`, Podman's `--stop-timeout`, Compose's
`stop_grace_period` and Kubernetes' `terminationGracePeriodSeconds` must
each be at least 10 s. With less, the engine ends Bazarr before its
database is closed.

### Tools in the image

Bazarr finds each of these on `PATH`, `/usr/local/bin`, and never
downloads one of its own:

- **ffmpeg and ffprobe**, side by side, for the subtitles inside video
  files and for subtitle sync;
- **mediainfo**, and its library, `libmediainfo.so.0`, in
  `/usr/local/mediainfo/lib`, which Bazarr's `knowit` loads to read the
  subtitle streams of a video;
- **unrar**, for the RAR archives subtitle providers serve. Bazarr reads
  7z and ZIP archives with its own Python code.

They come from the `ghcr.io/divbast/ffmpeg:bazarr`,
`ghcr.io/divbast/mediainfo` and `ghcr.io/divbast/unrar` carriers of
divbast/native-tools, by digest. Each tool's licence notices are in
`/usr/local/share/doc/ffmpeg`, `/usr/local/share/doc/mediainfo` and
`/usr/local/share/doc/unrar`.

## What the image changes

Bazarr ships its own copies of most of the Python packages it uses, in
`libs/`, and Python loads those first. The image keeps them as Bazarr
ships them but for five, which it replaces with newer releases that fix
the advisories the scan reports in Bazarr's copies: certifi,
dnspython, msgpack, oauthlib and soupsieve. Each is the release
`uv.lock` holds in its dependency group `vendored`, which
`python/sources.toml` lists, held to its sha256, and pure Python, as
Bazarr's copy is. The build removes every file of
Bazarr's copy first, checks that each package left in `libs/` still gets
what it requires of the new release, and fails when Bazarr's own copy is
already as new as the pin, so a replacement that no longer helps goes.

The image also makes four small changes, each a patch in
`build/patches` that says why. Three change Bazarr's own code, and one
changes a bundled library's code, knowit's, which Bazarr ships in its
`libs/`:

- `main-wait.patch`: after the UI's Restart or Shutdown, Bazarr's main
  thread waits, 5 seconds at most, for the thread that writes the file
  that tells the launcher what to do. Without it, Bazarr sometimes exits
  before that file is written, and the launcher, finding none, exits 150
  instead of starting Bazarr again or stopping cleanly.
- `stop-jobs.patch`: on a stop, Bazarr first starts no new job, then
  waits, 2 seconds at most, for running jobs to end before it closes its
  database. Without it, a job that uses the database while it closes can
  end Bazarr before it writes the file that says it stopped, and the
  container exits 150, with SQLite's write-ahead log left behind.
- `knowit-version.patch`, the bundled library's: knowit asks MediaInfo
  for its version through a connection of its own. Without it, two
  analyses that start at once, as Bazarr's Sonarr and Radarr syncs do at
  every start, can read each other's answer, and one file is then listed
  with no embedded subtitles.
- `config-hostname.patch`: Bazarr's hostname setting stays text. Without
  it, a hostname that reads as a number, as about one container
  hostname in 160 does (such as `92976e276595`), is stored as a number,
  and Bazarr then refuses every settings save, with a 406, until the
  hostname is changed; a hostname saved as digits alone in the settings
  is refused the same way. A `config.yaml` that already holds such a
  number is repaired at the next start, to the container's hostname.

The build applies each patch only to the code it was written for, and
fails, naming the patch, when a new Bazarr changes that code. All four
patches are in the image's SBOM, as changes to Bazarr. Nothing else in
Bazarr is changed.

## Health

`divbast-bazarr health` reads Bazarr's base URL from
`/config/config/config.yaml`, then asks Bazarr, from inside the
container, for `<base URL>/api/system/ping`, which needs no API key, and
checks that it answers 200 and `{"status": "OK"}`. It also checks, in
the container's `/proc/net/tcp6` and `/proc/net/tcp`, that Bazarr
listens on 8080 on every address, so the container's port reaches it.
It prints nothing and exits 0 when both hold, and one `config: <reason>`,
`ping: <reason>` or `listen: <reason>` line and exit 1 when one does not.

The image's `HEALTHCHECK` runs it every 30 seconds, with a timeout of 10
seconds, a start period of 180 seconds and 3 retries; Docker reads it.
The start period is long because Bazarr checks for new releases and
fetches its announcements before its web server starts, and where
outbound traffic gets no answer each check waits out its timeout: such a
start took about 160 s. Podman never sees the `HEALTHCHECK` of an image
published as an OCI index, so pass the same command as
`--health-cmd '["/usr/local/bin/divbast-bazarr","health"]'`, and
`--health-start-period 180s`, or `HealthCmd=` and `HealthStartPeriod=`
in a Quadlet, as above. The command must be given in exec
form: there is no shell to run it as one string.

## The pipeline

Every pull request, and the merge queue, runs divbast/ci's `app-check.yml`:
lint (the Go code, the Containerfile, the workflows, REUSE, the Python
helpers, and the uv project against Bazarr's requirements), a build for
amd64 and arm64 once every image the build starts from is verified, the
acceptance suite under Docker and rootless Podman, and the scan. A daily
slot publishes main when it has moved since the last image.

### Publishing

A merge never publishes. The daily slot publishes `main` when `main` moved
since the commit the published `:latest` was built from, and the button, a
manual run of `build` from `main`, publishes at once. A publish pushes an
index of the amd64 and arm64 images, attests it, verifies the
attestation, and only then tags it twice: with Bazarr's version, the
Containerfile's `BAZARR_VERSION`, and with `latest`. It ends by checking,
as an anonymous client, that both tags are the attested index.

It publishes `ghcr.io/divbast/bazarr`.

### The scan

The scan fails a change only on a HIGH or CRITICAL finding that the
published image does not have already. No image scan can tell what
ffmpeg, ffprobe, mediainfo, its library and unrar are, since they come
from a carrier, so the image names them in an SBOM,
`/usr/local/share/divbast/sbom.cdx.json`, which its
`io.github.divbast.scan.sboms` label declares, and the scan judges them
by it. Each tool's component is its carrier's own; only where it sits in
the image is added. The SBOM also names Bazarr, by its commit, with the
four patches.

`openvex.json` argues two findings that Bazarr 1.6.3's OIDC login
brought in, both `not_affected`: python-jose 3.5.0 (GHSA-3qf3-8w2g-rqmx)
and ecdsa 0.19.2 (GHSA-wj6h-64fc-37mp). Bazarr's `oidc.py` verifies
tokens only with RS and ES algorithms, which it passes to jose as the one
allowed algorithm, so jose's HMAC key is never built, and it only
verifies signatures, never signs. Neither library has a fix. Each
statement names its exact version, so a new version of either brings the
finding back to be looked at; remove a statement when Bazarr stops
shipping that library.

## Dependency updates

Renovate opens a pull request for each new input, and adds it to the
merge queue once every check passes:

- each stable Bazarr release, with its commit, and never a beta;
- each new digest of the three carriers, `ghcr.io/divbast/ffmpeg:bazarr`,
  `ghcr.io/divbast/mediainfo:latest` and `ghcr.io/divbast/unrar:latest`,
  which divbast/native-tools publishes;
- each Python package in `uv.lock`, within the ranges `pyproject.toml`
  gives it: what Bazarr's requirements name, the packages the source
  builds need, and the five releases that replace Bazarr's own copies;
- the Docker Hardened Images, with the Python runtime and its `-dev`
  image in one pull request, and the packages the build stages install,
  all in one pull request.

The Python packages are a uv project. divbast/ci's `divbast-pins`
writes `pyproject.toml` from Bazarr's `requirements.txt` at the pinned
commit and `python/sources.toml`, and has uv resolve it into `uv.lock`.
A pull request that moves Bazarr, the DHI Python, `uv.lock` or
divbast/ci runs it, so the project moves with them. Renovate moves a package within the range
`pyproject.toml` gives it, and never a range, so it proposes no version
the build must refuse: numpy stays below Bazarr's `<2.4.0`. Each resolve
takes the newest release that fits.
A source build's own requirements come from its source release: lxml
names the Cython its build needs, and the command writes that range
into the project, so the pull request that moves lxml moves Cython with
it.

Two images move to a new minor or major by hand:

- **Python stays on 3.13**, the newest Python Bazarr's stable release
  supports; Bazarr warns at its start on a newer one. Renovate takes each
  3.13 release and no newer one. When a stable Bazarr supports a newer
  Python, change the Python rule in `renovate.json`, and Renovate then
  proposes that Python. `upstream` reads the limit from Bazarr's
  `bazarr.py` at the pinned commit, and fails when the image's Python is
  newer.
- **Node stays on the major Bazarr's `frontend/.nvmrc` names**, 24 now.
  Renovate takes each release of that major. When a stable Bazarr moves
  `.nvmrc`, its pull request fails `upstream`, which reads that file
  at the new commit; change the Node rule in `renovate.json` to the new
  major, and Renovate then proposes it.

`test/fixtures/Containerfile`, which made the suite's committed media
files, is never updated by Renovate: its pins are the record of what
made them, and move only when `just fixtures` makes them again.

Each green Renovate update joins the merge queue of `main`, which tests it on
top of `main` and merges it with a squash. Renovate rebases an open update
only when it conflicts with `main`, and a pull request that fails in the
queue is marked red until its next commit.

The repository variable `BAZARR_AUTOMERGE` stops Renovate queueing when
it is anything but `enabled`:

```bash
gh variable set BAZARR_AUTOMERGE --body disabled
```

## Development

- `just setup` checks out divbast/ci at the commit the workflows pin and
  installs the toolchain.
- `just build` builds the image, `localhost/bazarr:dev`, under the engine
  `ENGINE` names, Docker unless it says `podman`. It needs a dhi.io
  login.
- `just acceptance` runs the acceptance suite against that image, and
  `just test` builds, then runs it. One test alone:
  `ENGINE=docker IMAGE=localhost/bazarr:dev mise exec -- go -C test test
  -run TestDockerStop ./acceptance/`.
- The Go code is two modules. The root module is the image's own code
  and `upstream`, whose command, `divbast-bazarr`, imports one package of
  divbast/ci's, `supervise`, from `.ci`, so that command builds only after
  `just setup`. `test` is the acceptance suite, which imports divbast/ci's
  harness from `.ci` and the root module from `..`. After each Go update of
  the root module, Renovate runs `go mod tidy` and then
  `go -C test mod tidy`, which brings `test` up to the root's versions.
- `just lint` runs every lint gate: the Go code of both modules and its
  tests, `upstream` among them, ruff and ty over the Python helpers,
  hadolint and `docker build --check`, REUSE, the workflows, and
  divbast/ci's `divbast-pins -check`. It needs the network, and a
  running Docker daemon logged in to dhi.io.
- `go run ./cmd/divbast-ci-checkout`, then
  `go -C .ci run ./cmd/divbast-pins -C ..`, runs divbast/ci's
  `divbast-pins`, which writes `pyproject.toml` and `uv.lock` from
  `python/sources.toml`, Bazarr's `requirements.txt` at the pinned commit
  and the Containerfile's DHI Python, and sets `ty.toml`'s
  `python-version` to that Python. Run it after a change to
  `python/sources.toml`; Renovate runs it in each pull request that moves
  Bazarr, the DHI Python, `uv.lock` or divbast/ci. It needs `uv` and Python 3.13, which
  `mise.toml` pins.
- `just fixtures` makes the suite's media files again, in
  `test/fixtures/Containerfile`'s build, never on the host.
- `just archive` and `just scan` write the image as an OCI archive, then
  scan it and the published `:latest`.

The acceptance suite runs every container under the image's own
confinement. It starts Bazarr on an empty `/config` and on settings
carried over from another install; checks that it is healthy, that its
web UI and API answer, and that nothing outside `/config` is written; and
tests its features on small committed media files: the subtitles inside
MKV and MP4 files, read by ffprobe and by MediaInfo and extracted through
Bazarr's API; subtitle sync, with each of its two voice detectors;
subtitles from RAR and 7z archives; a `.strm` file over HTTPS; a
PostgreSQL database; and the calls Bazarr makes to Sonarr and Radarr,
against a stand-in that answers them. It also tests the UI's Restart and
Shutdown, and the engine's stop, as described above, and imports every
module of every package in the venv, so a set of packages that cannot
import together fails the pull request, not Bazarr.

The recipes that call GitHub, pinact's and zizmor's, read a fine-grained
personal access token from `GITHUB_TOKEN`: divbast/ci's README says which,
and how to pass it.

## AI/LLM Disclosure

This project was developed with significant LLM involvement. Each git commit contains an `Assisted-by:` tag detailing the particular model/tool used.
