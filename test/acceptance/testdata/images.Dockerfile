# SPDX-License-Identifier: GPL-3.0-only
# SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

# The images the acceptance suite runs beside Bazarr's, each pinned by tag
# and digest. Nothing builds this file: the suite reads each FROM's image
# by its stage name, and Renovate's dockerfile manager reads it as it reads
# any Dockerfile, so the pins move as the Containerfile's do.

# TestPostgres's database: PostgreSQL's official image, at 18, the major
# DHI's libpq, which Bazarr's psycopg2 is built against, is, on Debian 13
# as the image is. Not Docker's hardened one: divbast/ci's test jobs run
# with no registry login, by design, since they run the image under test
# alone, and dhi.io refuses an anonymous pull; docker.io's official images
# take one. It takes the same POSTGRES_USER, POSTGRES_PASSWORD and
# POSTGRES_DB, and drops from root to its postgres user itself.
FROM docker.io/library/postgres:18.7-trixie@sha256:768da55bc59463b98ff61568830df30af8bd092a37cd58b96de65ce3ceb8b2a1 AS postgres
