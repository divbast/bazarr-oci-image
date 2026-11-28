# SPDX-License-Identifier: GPL-3.0-only
# SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

# The images the acceptance suite runs beside Bazarr's, each pinned by tag
# and digest. Nothing builds this file: the suite reads each FROM's image
# by its stage name, and Renovate's dockerfile manager reads it as it reads
# any Dockerfile, so the pins move as the Containerfile's do.

# TestPostgres's database: Docker's hardened PostgreSQL, at 18, the major
# DHI's libpq, which Bazarr's psycopg2 is built against, is. Its Alpine
# build, which DHI rebuilds less often: when this was pinned, the Debian
# build's one digest was younger than the three days every external input
# waits, and the tag names no older one. The database runs in a container
# of its own, so its libc is its own.
FROM dhi.io/postgres:18.7-alpine3.24@sha256:1aac9fc413387ff382fa3d52b6646d0dc97f6e555699b6a8511398f1cf91d30b AS postgres
