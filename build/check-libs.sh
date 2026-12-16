#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-only
# SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

# Usage: check-libs.sh APP_DIR
#
# Fails if APP_DIR/libs or APP_DIR/custom_libs, the Python packages Bazarr
# vendors, hold a symbolic link, which could lead Python's import to a
# folder this check never looks into, or a compiled file: an ELF, Mach-O
# or PE binary by its first bytes, or anything named *.so, *.so.*,
# *.dylib or *.pyd. Python puts both folders in front of sys.path, so
# what they hold shadows every package the image installs and builds
# itself, and no image scan sees inside them. A vendored binary is also
# one nobody built here: each one a release adds has to be looked at before
# the image ships it. (The Containerfile deletes upstream's stray macOS
# Mach-O libraries first, which Linux never loads.) Each such file
# is listed, one a line, and the script exits 1; with none it prints a
# count of 0 and exits 0.
set -euo pipefail

if (($# != 1)); then
	echo "usage: check-libs.sh APP_DIR" >&2
	exit 2
fi
app=$1

list=$(mktemp)
trap 'rm -f "${list}"' EXIT
found=()
checked=0
for dir in libs custom_libs; do
	if [[ ! -d "${app}/${dir}" ]]; then
		echo "ERROR: ${app}/${dir} is not a directory" >&2
		exit 2
	fi
	find "${app}/${dir}" \( -type f -o -type l \) -print0 >"${list}"
	while IFS= read -r -d '' file; do
		checked=$((checked + 1))
		if [[ -L "${file}" ]]; then
			found+=("${file} (symbolic link)")
			continue
		fi
		case "${file##*/}" in
		*.so | *.so.* | *.dylib | *.pyd)
			found+=("${file}")
			continue
			;;
		*) ;;
		esac
		[[ -f "${file}" ]] || continue
		# The first four bytes, as hex: 7f454c46 is ELF; feedface, feedfacf
		# and their byte-swapped forms are Mach-O; cafebabe is a universal
		# Mach-O (and a Java class); and a file starting with MZ is PE.
		magic=$(head -c 4 "${file}" | od -An -tx1 | tr -d ' \n')
		case "${magic}" in
		7f454c46 | feedface | feedfacf | cefaedfe | cffaedfe | cafebabe | 4d5a*)
			found+=("${file}")
			;;
		*) ;;
		esac
	done <"${list}"
done

if ((${#found[@]})); then
	echo "ERROR: ${#found[@]} compiled file(s) or link(s) in Bazarr's libs or custom_libs:" >&2
	printf '  %s\n' "${found[@]}" >&2
	exit 1
fi
echo "check-libs: ${checked} files in libs and custom_libs, 0 compiled"
