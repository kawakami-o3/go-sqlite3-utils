#!/bin/sh
# Builds the reference sqlite3 shell the differential tests compare against:
# release 3.54.1 with the default compile options (the amalgamation's
# ./configure with no options). Code generation depends on the version and
# on some options, so the tests skip any other build.
#
#   scripts/build-sqlite.sh [PREFIX]
#
# The shell is installed as PREFIX/bin/sqlite3 (default
# ${XDG_CACHE_HOME:-$HOME/.cache}/go-sqlite3-utils/sqlite-3.54.1). Run the
# tests with SQLITE3 set to it. Next to it, PREFIX/bin/sqlite3-steps
# (scripts/steps.c, built as the shell is) steps statements interleaved on
# one connection, for the tests the shell cannot run.
set -eu

steps_c=$(cd "$(dirname "$0")" && pwd)/steps.c

version=3540100
sha256=926ef8d3eab93fbf6e06011901273eec076b25594a4e1cdadd50c987f4f6d64e
prefix=${1:-${XDG_CACHE_HOME:-$HOME/.cache}/go-sqlite3-utils/sqlite-3.54.1}

if [ -x "$prefix/bin/sqlite3" ] && [ -x "$prefix/bin/sqlite3-steps" ]; then
	echo "$prefix/bin/sqlite3"
	exit 0
fi

work=$(mktemp -d "${TMPDIR:-/tmp}/sqlite-build.XXXXXX")
trap 'rm -rf "$work"' EXIT
cd "$work"
curl -fsSLo sqlite.tar.gz "https://www.sqlite.org/2026/sqlite-autoconf-$version.tar.gz"
if command -v sha256sum >/dev/null 2>&1; then
	echo "$sha256  sqlite.tar.gz" | sha256sum -c - >/dev/null
else
	echo "$sha256  sqlite.tar.gz" | shasum -a 256 -c - >/dev/null
fi
tar xzf sqlite.tar.gz
cd "sqlite-autoconf-$version"
./configure --prefix="$prefix" --disable-shared >/dev/null
make -j4 sqlite3 >/dev/null
# The shell's own rule, with steps.c in place of shell.c.
cp "$steps_c" steps.c
make -f Makefile -f - sqlite3-steps >/dev/null <<'EOF'
sqlite3-steps: steps.c sqlite3.c
	$(CC) -o $@ steps.c $(sqlite3-shell-link-flags.$(ENABLE_STATIC_SHELL)) -I. $(OPT_FEATURE_FLAGS) $(SHELL_OPT) $(CFLAGS)
EOF
mkdir -p "$prefix/bin"
cp sqlite3 sqlite3-steps "$prefix/bin/"
echo "$prefix/bin/sqlite3"
