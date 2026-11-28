#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-only
# SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

# make-fixtures SPEECH SRC OUT: writes the acceptance suite's media to
# "OUT/Ünïcode Show/", from SPEECH, the recording test/fixtures/Containerfile
# fetches, and SRC/cues.tsv, the cues spoken in its first 21.5 s. It runs
# in that Containerfile's build stage, on its own FFmpeg, never on the
# host. Each line of cues.tsv is a cue's start and end in seconds, then
# its text in English, French, German and Spanish, tab-separated. The
# times are where FFmpeg's silencedetect (highpass=f=120, noise -25 dB, at
# least 0.25 s) finds each phrase starts and ends; the text follows
# LibriVox's preamble and Giles's title as the reader says them, and was
# not checked word for word against the recording.
#
# It writes:
#   S01E01 – Pilot.mkv  the speech as Opus, a still video, and three
#                       subtitle streams: English ass, French subrip and
#                       German webvtt
#   S01E01 – Pilot.mp4  the same speech and video, with Spanish mov_text
#   offset.srt          the English cues, each 2.0 s later
#   subs.7z             S01E02 – Second.de.srt, then S01E01 – Pilot.en.srt,
#                       in one LZMA2 stream, as bsdtar writes 7z
#
# subs.rar is not made here, since no rar is a build input: it holds the
# same two files as subs.7z, in the same order, taken from it, and was
# made with RARLAB's rar 7.23 for Linux (rarlinux-x64-723.tar.gz, sha256
# 759b4b6aa0d9f77131882162951193f3a0e54bf60e1d8dc4255aa308accab588), in a
# container of this Containerfile's DHI image, as `rar a -ma5 -s -ds -m5
# -ep subs.rar "S01E02 – Second.de.srt" "S01E01 – Pilot.en.srt"`: RAR5,
# solid, in that order, so that reading the second file needs the first.
set -euo pipefail

# bsdtar writes 7z names as UTF-16, converted from the locale's charset
export LC_ALL=C.UTF-8

speech="${1:?usage: make-fixtures SPEECH SRC OUT}"
src="${2:?usage: make-fixtures SPEECH SRC OUT}"
out="${3:?usage: make-fixtures SPEECH SRC OUT}/Ünïcode Show"
work="$(mktemp -d)"
duration=21.5
mkdir -p "${out}"

# srt COLUMN SHIFT: cues.tsv's text in COLUMN as SubRip, every cue SHIFT
# seconds later
srt() {
	awk -F '\t' -v col="${1}" -v shift="${2}" '
		function ts(s,   ms) {
			ms = int((s + shift) * 1000 + 0.5)
			return sprintf("%02d:%02d:%02d,%03d", int(ms / 3600000), int(ms / 60000) % 60, int(ms / 1000) % 60, ms % 1000)
		}
		{ printf "%d\n%s --> %s\n%s\n\n", NR, ts($1), ts($2), $col }
	' "${src}/cues.tsv"
}

# ff runs FFmpeg with no date or version written into what it makes, so
# that the same inputs make the same bytes. Its last argument is the
# output, which the flags go before
ff() {
	ffmpeg -hide_banner -nostdin -loglevel error -y "${@:1:$#-1}" -fflags +bitexact -flags +bitexact "${@: -1}"
}

srt 3 0 >"${work}/en.srt"
srt 4 0 >"${work}/fr.srt"
srt 5 0 >"${work}/de.srt"
srt 6 0 >"${work}/es.srt"
srt 3 2.0 >"${out}/offset.srt"

ff -i "${work}/en.srt" -c:s ass "${work}/en.ass"
ff -i "${work}/de.srt" -c:s webvtt "${work}/de.vtt"
ff -i "${speech}" -t "${duration}" -ac 1 -ar 48000 -c:a libopus -b:a 24k "${work}/speech.opus"
ff -f lavfi -i "color=c=black:s=64x36:r=2:d=${duration}" -c:v mpeg4 -q:v 31 "${work}/video.mkv"

ff -i "${work}/video.mkv" -i "${work}/speech.opus" -i "${work}/en.ass" -i "${work}/fr.srt" -i "${work}/de.vtt" \
	-map 0:v -map 1:a -map 2:s -map 3:s -map 4:s -c:v copy -c:a copy -c:s:0 ass -c:s:1 subrip -c:s:2 webvtt \
	-metadata:s:a:0 language=eng -metadata:s:s:0 language=eng -metadata:s:s:1 language=fre -metadata:s:s:2 language=ger \
	-metadata title="Pilot" "${out}/S01E01 – Pilot.mkv"
ff -i "${work}/video.mkv" -i "${work}/speech.opus" -i "${work}/es.srt" \
	-map 0:v -map 1:a -map 2:s -c:v copy -c:a copy -c:s mov_text \
	-metadata:s:a:0 language=eng -metadata:s:s:0 language=spa "${out}/S01E01 – Pilot.mp4"

mkdir "${work}/archive"
cp "${work}/de.srt" "${work}/archive/S01E02 – Second.de.srt"
cp "${work}/en.srt" "${work}/archive/S01E01 – Pilot.en.srt"
touch -d '2026-01-01 00:00:00 UTC' "${work}/archive/"*
(cd "${work}/archive" && bsdtar --format 7zip --options 7zip:compression=lzma2 -cf "${out}/subs.7z" \
	"S01E02 – Second.de.srt" "S01E01 – Pilot.en.srt")

for f in "${out}"/*; do
	size="$(stat -c %s "${f}")"
	if ((size >= 1048576)); then
		echo "make-fixtures: ${f} is ${size} bytes, and every fixture must be under 1 MB" >&2
		exit 1
	fi
done
rm -rf "${work}"
