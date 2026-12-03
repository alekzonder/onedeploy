#!/bin/sh
# Installer for onedeploy: https://github.com/alekzonder/onedeploy
#
# Downloads a release from GitHub, keeps every version in its own directory,
# points a symlink in a bin directory at the chosen one and copies the
# bundled modules of that version into the modules directory.
#
#   curl -fsSL https://raw.githubusercontent.com/alekzonder/onedeploy/main/install.sh | sh
#   curl -fsSL .../install.sh | sh -s -- --version 0.1.0
set -eu

REPO="alekzonder/onedeploy"
MODULES="docker"
API="${ONEDEPLOY_GITHUB_API:-https://api.github.com}"
DOWNLOAD="${ONEDEPLOY_DOWNLOAD_URL:-https://github.com/$REPO/releases/download}"

usage() {
	cat <<EOF
Install onedeploy from GitHub releases.

Usage: install.sh [options]

Options:
  --version <v>      version to install, e.g. 0.1.0 (default: the latest release)
  --root <dir>       where versions are kept, as <dir>/versions/<v>/onedeploy
  --bin-dir <dir>    where the "onedeploy" symlink is created
  --modules-dir <d>  where the bundled modules (docker) go
  --no-modules       install onedeploy only, without modules
  -h, --help         show this help

Defaults:
  Linux   --root /usr/local/lib/onedeploy  --bin-dir /usr/local/bin
          --modules-dir /usr/lib/onedeploy/modules   (sudo is used if needed)
  macOS   --root ~/.local/share/onedeploy  --bin-dir ~/.local/bin
          --modules-dir ~/.local/lib/onedeploy/modules

Environment:
  ONEDEPLOY_VERSION  same as --version
  GITHUB_TOKEN       GitHub token for the API call that finds the latest
                     release (raises its rate limit); never sent elsewhere

A version that is already installed is not downloaded again: the symlink is
switched to it and its modules are copied into the modules directory. Older versions are kept; delete their directories under
<root>/versions when you no longer need them.
EOF
}

say() { printf '%s\n' "$*"; }
die() {
	printf 'install.sh: %s\n' "$*" >&2
	exit 1
}

need_value() { [ $# -ge 2 ] || die "option $1 needs a value"; }

# main is the whole installer; it is called on the last line, so that a
# script cut short by a broken download (curl | sh) runs nothing.
main() {
	VERSION="${ONEDEPLOY_VERSION:-}"
	ROOT=""
	BIN_DIR=""
	MODULES_DIR=""
	WITH_MODULES=1

	while [ $# -gt 0 ]; do
		case "$1" in
		--version) need_value "$@"; VERSION="$2"; shift 2 ;;
		--root) need_value "$@"; ROOT="$2"; shift 2 ;;
		--bin-dir) need_value "$@"; BIN_DIR="$2"; shift 2 ;;
		--modules-dir) need_value "$@"; MODULES_DIR="$2"; shift 2 ;;
		--no-modules) WITH_MODULES=0; shift ;;
		-h | --help) usage; exit 0 ;;
		*) die "unknown option: $1 (see --help)" ;;
		esac
	done

	# --- platform -------------------------------------------------------------

	case "$(uname -s)" in
	Linux)
		OS=linux
		: "${ROOT:=/usr/local/lib/onedeploy}"
		: "${BIN_DIR:=/usr/local/bin}"
		: "${MODULES_DIR:=/usr/lib/onedeploy/modules}"
		;;
	Darwin)
		OS=darwin
		: "${ROOT:=$HOME/.local/share/onedeploy}"
		: "${BIN_DIR:=$HOME/.local/bin}"
		: "${MODULES_DIR:=$HOME/.local/lib/onedeploy/modules}"
		;;
	*) die "unsupported system: $(uname -s) (onedeploy is released for Linux and macOS)" ;;
	esac

	case "$(uname -m)" in
	x86_64 | amd64) ARCH=amd64 ;;
	arm64 | aarch64) ARCH=arm64 ;;
	*) die "unsupported architecture: $(uname -m) (onedeploy is released for amd64 and arm64)" ;;
	esac

	# --- tools ----------------------------------------------------------------

	have() { command -v "$1" >/dev/null 2>&1; }

	# fetch <url> <file>: a download, without credentials. Release assets
	# are redirected to other hosts, which must never see the token.
	fetch() {
		if have curl; then
			curl -fsSL -o "$2" "$1"
		elif have wget; then
			wget -q -O "$2" "$1"
		else
			die "curl or wget is required"
		fi
	}

	# fetch_api <url> <file>: a call of the GitHub API, with GITHUB_TOKEN when
	# it is set.
	fetch_api() {
		if [ -z "${GITHUB_TOKEN:-}" ]; then
			fetch "$1" "$2"
		elif have curl; then
			curl -fsSL -H "Authorization: Bearer $GITHUB_TOKEN" -o "$2" "$1"
		elif have wget; then
			wget -q --header="Authorization: Bearer $GITHUB_TOKEN" -O "$2" "$1"
		else
			die "curl or wget is required"
		fi
	}

	sha256() {
		if have sha256sum; then
			sha256sum "$1" | awk '{print $1}'
		elif have shasum; then
			shasum -a 256 "$1" | awk '{print $1}'
		else
			die "sha256sum or shasum is required to verify the download"
		fi
	}

	TMP="$(mktemp -d)"
	trap 'rm -rf "$TMP"' EXIT

	# --- version --------------------------------------------------------------

	if [ -z "$VERSION" ]; then
		fetch_api "$API/repos/$REPO/releases/latest" "$TMP/latest.json" ||
			die "cannot ask GitHub for the latest release of $REPO (rate limit? set GITHUB_TOKEN or pass --version)"
		VERSION="$(sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$TMP/latest.json" | head -n 1)"
		[ -n "$VERSION" ] || die "GitHub did not name a latest release of $REPO; pass --version"
	fi
	VERSION="${VERSION#v}"
	case "$VERSION" in
	"" | *[!0-9A-Za-z.+-]*) die "invalid version: $VERSION" ;;
	esac

	VERSION_DIR="$ROOT/versions/$VERSION"
	TARGET="$VERSION_DIR/onedeploy"
	LINK="$BIN_DIR/onedeploy"

	[ ! -d "$LINK" ] || [ -L "$LINK" ] || die "$LINK is a directory, refusing to replace it"

	# --- privileges -----------------------------------------------------------

	# writable <dir>: can we create things in dir, or in its nearest existing parent?
	writable() {
		d="$1"
		while [ ! -e "$d" ]; do d="$(dirname "$d")"; done
		[ -d "$d" ] && [ -w "$d" ]
	}

	SUDO=""
	needs_root=0
	writable "$ROOT/versions" || needs_root=1
	writable "$BIN_DIR" || needs_root=1
	if [ "$WITH_MODULES" = 1 ]; then
		writable "$MODULES_DIR" || needs_root=1
	fi
	if [ "$needs_root" = 1 ] && [ "$(id -u)" != 0 ]; then
		have sudo || die "no write access to $ROOT, $BIN_DIR or $MODULES_DIR and no sudo; run as root or pass --root/--bin-dir/--modules-dir"
		say "root access is needed to write to $ROOT and $BIN_DIR, using sudo"
		SUDO="sudo"
	fi

	# --- download -------------------------------------------------------------

	PROGRAMS="onedeploy"
	if [ "$WITH_MODULES" = 1 ]; then
		for m in $MODULES; do PROGRAMS="$PROGRAMS onedeploy-$m"; done
	fi

	# Everything that is missing is downloaded and verified before anything is
	# installed, so a broken download leaves the host as it was.
	missing=""
	for p in $PROGRAMS; do
		[ -x "$VERSION_DIR/$p" ] || missing="$missing $p"
	done

	if [ -z "$missing" ]; then
		say "onedeploy $VERSION is already in $VERSION_DIR"
	else
		say "downloading onedeploy $VERSION for $OS/$ARCH"
		fetch "$DOWNLOAD/v$VERSION/checksums.txt" "$TMP/checksums.txt" ||
			die "cannot download checksums.txt of version $VERSION: no such release"
		for p in $missing; do
			asset="${p}_${OS}_${ARCH}"
			fetch "$DOWNLOAD/v$VERSION/$asset" "$TMP/$p" ||
				die "cannot download $asset of version $VERSION: no build for $OS/$ARCH"
			want="$(awk -v name="$asset" '$2 == name || $2 == "*" name {print $1; exit}' "$TMP/checksums.txt")"
			[ -n "$want" ] || die "checksums.txt of version $VERSION has no entry for $asset"
			got="$(sha256 "$TMP/$p")"
			[ "$want" = "$got" ] || die "checksum mismatch for $asset: expected $want, got $got"
			chmod 0755 "$TMP/$p"
		done
		case " $missing " in
		*" onedeploy "*)
			"$TMP/onedeploy" version >/dev/null 2>&1 || die "the downloaded onedeploy $VERSION does not run on this machine"
			;;
		esac

		$SUDO mkdir -p "$VERSION_DIR"
		for p in $missing; do
			# copy under a temporary name first, so a visible binary is always complete
			$SUDO cp "$TMP/$p" "$VERSION_DIR/$p.tmp.$$"
			$SUDO chmod 0755 "$VERSION_DIR/$p.tmp.$$"
			$SUDO mv -f "$VERSION_DIR/$p.tmp.$$" "$VERSION_DIR/$p"
		done
	fi

	# --- symlink --------------------------------------------------------------

	$SUDO mkdir -p "$BIN_DIR"
	if [ -e "$LINK" ] && [ ! -L "$LINK" ]; then
		say "replacing the existing file $LINK with a symlink"
	fi
	$SUDO ln -sfn "$TARGET" "$LINK"
	say "installed: $LINK -> $TARGET"

	# --- modules --------------------------------------------------------------

	if [ "$WITH_MODULES" = 1 ]; then
		say "installing modules ($MODULES) into $MODULES_DIR"
		$SUDO mkdir -p "$MODULES_DIR"
		for m in $MODULES; do
			$SUDO cp "$VERSION_DIR/onedeploy-$m" "$MODULES_DIR/onedeploy-$m.tmp.$$"
			$SUDO chmod 0755 "$MODULES_DIR/onedeploy-$m.tmp.$$"
			$SUDO mv -f "$MODULES_DIR/onedeploy-$m.tmp.$$" "$MODULES_DIR/onedeploy-$m"
		done
	fi

	# --- done -----------------------------------------------------------------

	case ":$PATH:" in
	*":$BIN_DIR:"*) ;;
	*)
		say ""
		say "note: $BIN_DIR is not in your PATH. Add this line to your shell profile (~/.zshrc, ~/.bashrc):"
		say "  export PATH=\"$BIN_DIR:\$PATH\""
		;;
	esac

	say ""
	"$LINK" version
}

main "$@"
