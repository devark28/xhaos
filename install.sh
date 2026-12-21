#!/bin/sh
# Xhaos installer and updater, for Linux servers with systemd (Debian/Ubuntu
# for the optional parts).
#
#   curl -fsSL https://raw.githubusercontent.com/devark28/xhaos/main/install.sh | sh
#
# First run: installs the release binary (checksum verified), creates the
# xhaos user, its data folder and a systemd service, and offers optional
# parts (build tools and languages, browsers, rootless containers, speech
# dictation, the optional command classifier model), each with what it is,
# why, and where it comes from. Later runs update the binary and ask before
# restarting.
#
# Options:
#   --yes              answer yes to every question (unattended), including
#                      adding the classifier model (2.1 GB)
#   --with a,b,c       install these parts without asking: devtools, flutter,
#                      browsers, podman, dictation, classifier (also to update
#                      them). classifier is the command model (2.1 GB), on by
#                      default (--without classifier skips it); the built-in
#                      command list needs no part.
#   --without a,b      skip these parts, without asking. --without dictation
#                      turns off the warm dictation service only (takes then
#                      start the sidecar per take, as before); nothing is deleted.
#   --no-restart       never restart a running Xhaos
#   --version vX.Y.Z   install that release instead of the latest
#   --help
#
# Environment (mostly for testing): XHAOS_VERSION, XHAOS_BASE_URL (where
# release archives are downloaded from), XHAOS_MODEL_BASE (the dictation
# model's folder), XHAOS_LLAMA_BASE (where the llama.cpp release tarball is
# downloaded from), XHAOS_CLASSIFIER_MODEL_BASE (the classifier model's folder),
# XHAOS_TEST_ROOT (a folder standing for / for the files Xhaos's service uses;
# only for scripts/test-install.sh).
#
# Xhaos's service file is written from /etc/xhaos/install.conf. Settings found
# in it that install.conf lacks (it was edited by hand) are kept: the ones the
# installer knows are saved to install.conf, the others are carried over and saved as EXTRA_ARGS and
# EXTRA_UNIT_LINES, with a warning. A change shows a diff first, and the old
# file is kept as xhaos.service.bak-YYYYMMDD-HHMMSS.
# The dictation part also runs the speech model as a warm service on a private
# Unix socket (xhaos-dictation.service, /run/xhaos-dictation); Xhaos sends takes there.
# Checksums are pinned in this file: a download from elsewhere must match them.
set -eu

REPO=devark28/xhaos
R=${XHAOS_TEST_ROOT:-}
BIN=$R/usr/local/bin/xhaos
HOME_DIR=$R/var/lib/xhaos
DATA=$HOME_DIR/data
CONF_DIR=$R/etc/xhaos
CONF=$CONF_DIR/install.conf
UNIT=$R/etc/systemd/system/xhaos.service
# The SHA-256 of the service file as this installer last wrote it: a file that
# differs was edited by hand since.
UNIT_SUM=$CONF_DIR/xhaos.service.sha256
STAMP=$(date +%Y%m%d-%H%M%S)
NL='
'
MARK="# Managed by the Xhaos installer (install.sh). Change settings in $CONF and re-run it."
BASE_URL=${XHAOS_BASE_URL:-https://github.com/$REPO/releases/download}
VERSION=${XHAOS_VERSION:-latest}
YES=no WITH="" WITHOUT="" RESTART=yes

usage() {
  cat <<'USAGE'
Xhaos installer and updater.
  curl -fsSL https://raw.githubusercontent.com/devark28/xhaos/main/install.sh | sh
Options:
  --yes              answer yes to every question (unattended), including
                     adding the classifier model (2.1 GB)
  --with a,b,c       install or update these parts without asking:
                     devtools, flutter, browsers, podman, dictation,
                     classifier (the command model, 2.1 GB; on by
                     default, --without skips it; the built-in command
                     list needs no part)
  --without a,b      skip these parts, without asking. --without dictation
                     turns off the warm dictation service only (takes then
                     start the sidecar per take, as before); nothing is deleted
  --no-restart       never restart a running Xhaos
  --version vX.Y.Z   install that release instead of the latest
USAGE
}

# ---- small helpers -----------------------------------------------------------

say() { printf '%s\n' "$*"; }
step() { printf '\n== %s\n' "$*"; }
die() { printf 'install.sh: %s\n' "$*" >&2; exit 1; }
has() { command -v "$1" >/dev/null 2>&1; }

case $R in
  "") ;;
  /?*) [ -d "$R" ] || die "XHAOS_TEST_ROOT is not a folder: $R" ;;
  *) die "XHAOS_TEST_ROOT must be an absolute path" ;;
esac

while [ $# -gt 0 ]; do
  case $1 in
    --yes|-y) YES=yes ;;
    --with) shift; WITH=",${1:-},";;
    --with=*) WITH=",${1#--with=},";;
    --without) shift; WITHOUT=",${1:-},";;
    --without=*) WITHOUT=",${1#--without=},";;
    --no-restart) RESTART=no ;;
    --version) shift; VERSION=${1:-latest} ;;
    --version=*) VERSION=${1#--version=} ;;
    --help|-h) usage; exit 0 ;;
    *) die "unknown option: $1 (see --help)" ;;
  esac
  shift
done

# Questions read the terminal, not stdin (which is this script under curl | sh).
TTY=""
if [ -r /dev/tty ] && (exec </dev/tty) 2>/dev/null; then TTY=/dev/tty; fi

# ask QUESTION DEFAULT(y|n): yes or no, from --yes, the terminal, or the default.
ask() {
  if [ "$YES" = yes ]; then return 0; fi
  if [ -z "$TTY" ]; then [ "$2" = y ]; return; fi
  if [ "$2" = y ]; then hint="[Y/n]"; else hint="[y/N]"; fi
  while :; do
    printf '%s %s ' "$1" "$hint" >"$TTY"
    read -r reply <"$TTY" || reply=""
    case $reply in
      "") [ "$2" = y ]; return ;;
      [Yy]*) return 0 ;;
      [Nn]*) return 1 ;;
    esac
  done
}

# prompt QUESTION DEFAULT: a line of text (the default when unattended).
prompt() {
  if [ "$YES" = yes ] || [ -z "$TTY" ]; then printf '%s' "$2"; return; fi
  printf '%s [%s] ' "$1" "$2" >"$TTY"
  read -r reply <"$TTY" || reply=""
  printf '%s' "${reply:-$2}"
}

# want PART: whether to install an optional part (asked with its description).
want() {
  case $WITH in *",$1,"*) return 0 ;; esac
  printf '\n%s\n' "$2"
  ask "  Install it?" "$3"
}

if [ "$(id -u)" -eq 0 ]; then SUDO=""; else has sudo || die "run as root, or install sudo"; SUDO=sudo; fi
run() { $SUDO "$@"; }
# Xhaos's folders are private to the xhaos user (700): look inside them as
# root, not as the person running the installer.
xtest() { $SUDO test "$@"; }
xsum() { $SUDO sha256sum "$1" 2>/dev/null | cut -c1-64; }
# as_user USER CMD…: a command as another user (runuser as root, else sudo -u).
as_user() { u=$1; shift; if [ -z "$SUDO" ]; then runuser -u "$u" -- "$@"; else sudo -u "$u" "$@"; fi; }
# The person installing (their user gets the per-user parts: Flutter, Podman).
ME=${SUDO_USER:-$(id -un)}
[ "$ME" = root ] && ME=""

[ "$(uname -s)" = Linux ] || die "Xhaos servers run on Linux"
case $(uname -m) in
  x86_64|amd64) ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  *) die "unsupported CPU: $(uname -m) (releases are built for amd64 and arm64)" ;;
esac
for tool in curl tar sha256sum; do has $tool || die "needs $tool"; done
# Retry downloads (GitHub can answer 5xx for a moment); --retry-all-errors
# needs curl 7.71+, so older ones retry only what curl calls transient.
RETRY="--retry 4 --retry-delay 3"
curl --help all 2>/dev/null | grep -q -- --retry-all-errors && RETRY="$RETRY --retry-all-errors"
# dl: curl with those retries ($RETRY is meant to split into its options).
# shellcheck disable=SC2086
dl() { curl $RETRY "$@"; }
SYSTEMD=no
[ -d "$R/run/systemd/system" ] && has systemctl && SYSTEMD=yes
APT=no
has apt-get && APT=yes

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

DICT=$HOME_DIR/dictation
MODEL_DIR=$DICT/models/whisper-large-v3-turbo
# The command classifier model (on by default; --without classifier skips it): llama.cpp's
# llama-server and a small model, as a service of its own on a private Unix socket.
# Xhaos's built-in list of build, test and
# lint commands needs none of it.
CLS=$HOME_DIR/classifier
LLAMA_TAG=b12110
LLAMA_DIR=$CLS/llama-$LLAMA_TAG
LLAMA_SUMS=$CLS/llama-$LLAMA_TAG.sha256sums
CLS_MODEL_FILE=qwen2.5-coder-3b-instruct-q4_k_m.gguf
CLS_MODEL=$CLS/models/$CLS_MODEL_FILE
# Both services listen on a Unix socket in a folder only the xhaos user can
# reach (systemd's RuntimeDirectory, made fresh at each start): on a loopback
# port, a sandboxed command could listen while one is down and answer in its
# place (an "allow" from the classifier).
CLS_RUN=/run/xhaos-classifier
CLS_SOCK=$CLS_RUN/classifier.sock
CLS_UNIT=$R/etc/systemd/system/xhaos-classifier.service
# The warm dictation service: the speech model loaded once, on a Unix socket.
DICT_RUN=/run/xhaos-dictation
DICT_SOCK=$DICT_RUN/dictation.sock
DICT_UNIT=$R/etc/systemd/system/xhaos-dictation.service

# Settings kept between runs (written back at the end).
PROJECTS="" PUBLIC_HOST="" TRUSTED_PROXY="" LISTEN=127.0.0.1 PORT=5180 NODE_URL=""
# Kept from hand edits of the service file: more flags for ExecStart (in its
# syntax), and more lines, one per line, as "[Section] Key=value".
EXTRA_ARGS="" EXTRA_UNIT_LINES=""
DEVTOOLS=no FLUTTER=no BROWSERS=no PODMAN=no DICTATION=no CLASSIFIER=no DICTATION_SERVICE=""
# SAVED_PARTS lists the optional parts whose setting the settings file holds
# (",classifier,"): a saved choice, yes or no, wins over --yes and the prompts.
SAVED_PARTS=""
# SAVED_OFF lists the parts a saved no left out in this run (for the summary).
SAVED_OFF=""
# UNDECIDED lists the optional parts this run neither installed nor refused: an
# unattended run skipped them, or the install failed. Their settings line is
# written only when they are yes, or when a saved choice holds (conf_part).
UNDECIDED=""
if [ -r "$CONF" ]; then
  # shellcheck source=/dev/null
  . "$CONF"
  for p in devtools flutter browsers podman dictation classifier; do
    if grep -q "^$(printf '%s' "$p" | tr '[:lower:]' '[:upper:]')=" "$CONF" 2>/dev/null; then
      SAVED_PARTS="$SAVED_PARTS$p,"
    fi
  done
  if [ -n "$SAVED_PARTS" ]; then SAVED_PARTS=",$SAVED_PARTS"; fi
  # Settings from before the warm service: installed dictation keeps it on (as
  # the classifier does). Only --without dictation stores 'no', so dictation
  # declined earlier and installed now still gets the service.
  [ -n "$DICTATION_SERVICE" ] || [ "$DICTATION" != yes ] || DICTATION_SERVICE=yes
else
  # No settings yet (a first install, or a server set up by hand): what is
  # already here counts as installed, so the service keeps using it.
  [ -x /opt/rust/cargo/bin/rustup ] && DEVTOOLS=yes
  xtest -d "$DATA/sandbox/flutter/.git" && FLUTTER=yes
  has google-chrome && has firefox && BROWSERS=yes
  has podman && has docker-compose && PODMAN=yes
  xtest -x "$DICT/venv/bin/python" && xtest -f "$MODEL_DIR/model.bin" && DICTATION=yes && DICTATION_SERVICE=yes
  xtest -x "$LLAMA_DIR/llama-server" && xtest -f "$CLS_MODEL" && CLASSIFIER=yes
fi
conf_has() { grep -q "^$1=" "$CONF" 2>/dev/null; }

# ---- what Xhaos's service file has now ---------------------------------------------
# An update once dropped -public-host and -trusted-proxy that had been added
# to the service file by hand (install.conf had neither), and the domain
# answered 403. So the service file is read before it is rewritten.

# unit_lines FILE: the file's settings as "[Section] Key=value", one per line,
# without comments and blank lines, continued lines (ending in \) joined.
unit_lines() {
  awk '
    { sub(/\r$/, ""); l = $0; sub(/^[ \t]+/, "", l); sub(/[ \t]+$/, "", l) }
    !cont && (l == "" || l ~ /^[#;]/) { next }
    !cont && l ~ /^\[.*\]$/ { sec = l; next }
    cont && l ~ /^[#;]/ { next }
    { if (cont) buf = buf " " l; else { buf = l; sub(/[ \t]*=[ \t]*/, "=", buf) } }
    buf ~ /\\$/ { sub(/[ \t]*\\$/, "", buf); cont = 1; next }
    { print sec " " buf; cont = 0 }
    END { if (cont) print sec " " buf }
  ' sec="[]" "$1"
}

# exec_items: the ExecStart value on stdin as its program (first line), then
# its arguments, a flag with its value on one line ("-public-host x"), each
# as written (quotes kept; systemd's quoting rules).
exec_items() {
  awk '{
    s = $0; n = length(s); tok = ""; q = ""; k = 0; on = 0
    for (i = 1; i <= n; i++) {
      c = substr(s, i, 1)
      if (q != "") {
        tok = tok c
        if (c == "\\" && q == "\"" && i < n) { i++; tok = tok substr(s, i, 1) }
        else if (c == q) q = ""
        continue
      }
      if (c == " " || c == "\t") { if (on) { t[++k] = tok; tok = ""; on = 0 }; continue }
      on = 1; tok = tok c
      if (c == "\"" || c == "\047") q = c
      else if (c == "\\" && i < n) { i++; tok = tok substr(s, i, 1) }
    }
    if (on) t[++k] = tok
    print t[1]
    for (i = 2; i <= k; i++) {
      if (t[i] ~ /^--?[A-Za-z]/ && t[i] !~ /=/ && t[i] !~ /^--?(verbose|version)$/ && i < k && t[i+1] !~ /^-/) { print t[i] " " t[i+1]; i++ }
      else print t[i]
    }
  }'
}

# unq VALUE: VALUE without one pair of outer quotes.
unq() {
  case $1 in
    \"*\") k_v=${1#\"}; k_v=${k_v%\"} ;;
    \'*\') k_v=${1#\'}; k_v=${k_v%\'} ;;
    *) k_v=$1 ;;
  esac
  printf '%s' "$k_v"
}
# item_name ITEM: a flag's name ("-public-host x" and "--public-host=x": public-host).
item_name() { k_n=${1#-}; k_n=${k_n#-}; k_n=${k_n%%[ =]*}; printf '%s' "$k_n"; }
# item_value ITEM: its value, unquoted (empty for a flag alone).
item_value() {
  k_f=${1%% *}
  case $k_f in
    *=*) unq "${1#*=}" ;;
    *) if [ "$k_f" != "$1" ]; then unq "${1#* }"; fi ;;
  esac
}
# unit_flag NAME: the value the service file gives -NAME (the last one).
unit_flag() {
  k_r=""
  while IFS= read -r k_it; do
    if [ "$(item_name "$k_it")" = "$1" ]; then k_r=$(item_value "$k_it"); fi
  done <"$TMP/old.items"
  printf '%s' "$k_r"
}
# env_assign VALUE: an Environment= value as NAME=value, when it holds one.
env_assign() { k_a=$(unq "$1"); case $k_a in *" "*) ;; *=*) printf '%s' "$k_a" ;; esac; }
# unit_env NAME: the value the service file gives the environment variable NAME.
unit_env() {
  k_r=""
  sed -n 's/^\[Service\] Environment=//p' "$TMP/old.lines" >"$TMP/old.env"
  while IFS= read -r k_e; do
    k_a=$(env_assign "$k_e")
    case $k_a in "$1="*) k_r=${k_a#"$1="} ;; esac
  done <"$TMP/old.env"
  printf '%s' "$k_r"
}
# unit_paths: the folders in the service file's ReadWritePaths, but Xhaos's own.
unit_paths() {
  sed -n 's/^\[Service\] ReadWritePaths=//p' "$TMP/old.lines" | tr '\t' ' ' | tr ' ' '\n' | grep '^/' | grep -vxF "$HOME_DIR" | tr '\n' ' ' | sed 's/ $//'
}
# adopt VAR LABEL VALUE DEFAULT: the service file gives LABEL VALUE. Saved as
# VAR when install.conf leaves VAR at its DEFAULT; install.conf's otherwise.
adopt() {
  k_c=""; eval "k_c=\${$1}"
  if [ -z "$3" ] || [ "$k_c" = "$3" ]; then return 0; fi
  if [ "$k_c" = "$4" ]; then
    eval "$1=\$3"
    say "Kept $2$3 from $UNIT; saved to $CONF ($1)."
  else
    say "Warning: $UNIT has $2$3, but $CONF has $1='$k_c': the service gets $CONF's."
  fi
}

# The service file's kind: none (not there), hand (written by hand), managed
# (as this installer last wrote it), or edited (written by the installer, then
# edited by hand, or written by an installer from before $UNIT_SUM).
UNIT_KIND=none
if [ -f "$UNIT" ]; then
  if ! grep -qF "$MARK" "$UNIT"; then UNIT_KIND=hand
  elif [ -r "$CONF" ] && [ "$(cat "$UNIT_SUM" 2>/dev/null)" = "$(sha256sum <"$UNIT" | cut -c1-64)" ]; then UNIT_KIND=managed
  else UNIT_KIND=edited
  fi
  unit_lines "$UNIT" >"$TMP/old.lines"
  sed -n 's/^\[Service\] ExecStart=//p' "$TMP/old.lines" | tail -n 1 | exec_items | sed 1d >"$TMP/old.items"
fi

# ---- the release -----------------------------------------------------------

step "Xhaos release"
if [ "$VERSION" = latest ]; then
  # The API (retried: it can answer 5xx for a moment), else the redirect of
  # the plain "latest release" page, which names the tag.
  VERSION=$(dl -fsSL "https://api.github.com/repos/$REPO/releases/latest" 2>/dev/null | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -n 1 || true)
  if [ -z "$VERSION" ]; then
    VERSION=$(dl -fsSI -o /dev/null -w '%{redirect_url}' "https://github.com/$REPO/releases/latest" 2>/dev/null | sed -n 's#.*/releases/tag/##p' || true)
  fi
  [ -n "$VERSION" ] || die "could not find the latest release on GitHub; try again, or pass --version vX.Y.Z"
fi
NAME="xhaos-$VERSION-linux-$ARCH"
say "Downloading $NAME from $BASE_URL/$VERSION/"
dl -fsSL -o "$TMP/$NAME.tar.gz" "$BASE_URL/$VERSION/$NAME.tar.gz" || die "download failed: $NAME.tar.gz"
dl -fsSL -o "$TMP/SHA256SUMS" "$BASE_URL/$VERSION/SHA256SUMS" || die "download failed: SHA256SUMS"
(cd "$TMP" && grep " \(\./\)\{0,1\}$NAME.tar.gz\$" SHA256SUMS | sed "s# \./# #" | sha256sum -c --status) || die "checksum mismatch: $NAME.tar.gz does not match SHA256SUMS"
say "Checksum OK."
tar -xzf "$TMP/$NAME.tar.gz" -C "$TMP"
NEW="$TMP/$NAME"
[ -x "$NEW/xhaos" ] || die "the archive has no xhaos binary"
OLD_VERSION=""
[ -x "$BIN" ] && OLD_VERSION=$("$BIN" -version 2>/dev/null || echo unknown)
NEW_VERSION=$("$NEW/xhaos" -version)
FIRST=yes
[ -n "$OLD_VERSION" ] && FIRST=no
if [ "$FIRST" = yes ]; then say "Installing Xhaos $NEW_VERSION."
elif [ "$OLD_VERSION" = "$NEW_VERSION" ]; then say "Xhaos $NEW_VERSION is already installed."
else say "Updating Xhaos $OLD_VERSION → $NEW_VERSION."
fi
CHANGED=no
if [ "$OLD_VERSION" != "$NEW_VERSION" ] || ! cmp -s "$NEW/xhaos" "$BIN"; then CHANGED=yes; fi
[ "$CHANGED" = yes ] && run install -m 755 "$NEW/xhaos" "$BIN"

# ---- the xhaos user, its folders, its git identity -------------------------------

step "The xhaos user and its data"
if ! id xhaos >/dev/null 2>&1; then
  run useradd --system --create-home --home-dir "$HOME_DIR" --shell /bin/bash xhaos
  say "Created the xhaos user (home $HOME_DIR)."
fi
run install -d -m 700 -o xhaos -g xhaos "$HOME_DIR" "$DATA"
# The service file tells where projects live, when install.conf does not.
if [ "$UNIT_KIND" != none ]; then
  found=$(unit_paths)
  if [ -z "$PROJECTS" ] && [ -n "$found" ]; then
    PROJECTS=$found
    say "Projects folders: $found (from $UNIT; saved to $CONF)."
  elif [ "$UNIT_KIND" != managed ]; then
    for p in $found; do
      case " $PROJECTS " in
        *" $p "*) ;;
        *) PROJECTS="$PROJECTS $p"; say "Kept the projects folder $p from $UNIT (ReadWritePaths); saved to $CONF (PROJECTS)." ;;
      esac
    done
  fi
fi
# Settings in a service file edited or written by hand.
if [ "$UNIT_KIND" = hand ] || [ "$UNIT_KIND" = edited ]; then
  adopt PUBLIC_HOST "-public-host " "$(unit_flag public-host)" ""
  adopt TRUSTED_PROXY "-trusted-proxy " "$(unit_flag trusted-proxy)" ""
  adopt NODE_URL "-node-url " "$(unit_flag node-url)" ""
  adopt LISTEN "WAILS_SERVER_HOST=" "$(unit_env WAILS_SERVER_HOST)" 127.0.0.1
  adopt PORT "WAILS_SERVER_PORT=" "$(unit_env WAILS_SERVER_PORT)" 5180
fi
# Asked on a first install only (or a binary with neither settings nor a
# service file): an update keeps what install.conf and the service file say,
# even none.
if [ -z "$PROJECTS" ] && { [ "$FIRST" = yes ] || { [ "$UNIT_KIND" = none ] && ! conf_has PROJECTS; }; }; then
  PROJECTS=$(prompt "Where will your projects live (folders, space-separated)?" "$R/srv/projects")
fi
for dir in $PROJECTS; do
  if [ ! -d "$dir" ]; then run install -d -m 755 -o xhaos -g xhaos "$dir"; say "Created $dir for projects."; fi
done
if [ -z "$(as_user xhaos git config --global user.name 2>/dev/null || true)" ] && has git; then
  gname=$(prompt "Git name for the agents' commits?" "Xhaos agents")
  gmail=$(prompt "Git email for the agents' commits?" "agents@$(hostname -f 2>/dev/null || hostname)")
  as_user xhaos git config --global user.name "$gname"
  as_user xhaos git config --global user.email "$gmail"
fi
[ -n "$PUBLIC_HOST" ] || [ "$FIRST" = no ] || PUBLIC_HOST=$(prompt "A domain name a reverse proxy serves Xhaos under (empty: none yet)?" "")
[ -n "$PUBLIC_HOST" ] && [ -z "$TRUSTED_PROXY" ] && TRUSTED_PROXY="127.0.0.1,::1"

# ---- optional parts --------------------------------------------------------------

apt_install() { run env DEBIAN_FRONTEND=noninteractive apt-get install -y -q "$@" >/dev/null; }
apt_updated=no
apt_update() { [ "$apt_updated" = yes ] || { run apt-get update -q >/dev/null; apt_updated=yes; }; }
needs_apt() { [ "$APT" = yes ] || { say "  Skipped: this part needs apt (Debian or Ubuntu)."; return 1; }; }

install_devtools() {
  needs_apt || return 0
  apt_update; apt_install build-essential pkg-config cmake libssl-dev unzip jq git
  say "  Go (latest stable, go.dev) in /usr/local/go"
  gov=$(curl -fsSL 'https://go.dev/dl/?mode=json' | sed -n 's/.*"version": *"\(go[0-9.]*\)".*/\1/p' | head -n 1)
  [ -n "$gov" ] || die "could not read the latest Go version from go.dev"
  goarch=$ARCH
  curl -fsSL -o "$TMP/go.tgz" "https://go.dev/dl/$gov.linux-$goarch.tar.gz"
  run rm -rf /usr/local/go && run tar -C /usr/local -xzf "$TMP/go.tgz" && run ln -sf /usr/local/go/bin/go /usr/local/go/bin/gofmt /usr/local/bin/
  say "  Node.js (current LTS, nodejs.org, through n) in /usr/local"
  run curl -fsSL -o /usr/local/bin/n https://raw.githubusercontent.com/tj/n/master/bin/n && run chmod 755 /usr/local/bin/n
  run n lts >/dev/null
  say "  Rust (rustup, rust-lang.org) in /opt/rust"
  if [ -x /opt/rust/cargo/bin/rustup ]; then run env RUSTUP_HOME=/opt/rust/rustup CARGO_HOME=/opt/rust/cargo /opt/rust/cargo/bin/rustup update >/dev/null
  else curl --proto '=https' --tlsv1.2 -sSf https://sh.rustup.rs | run env RUSTUP_HOME=/opt/rust/rustup CARGO_HOME=/opt/rust/cargo sh -s -- -y -q --no-modify-path --profile minimal -c rustfmt -c clippy
  fi
  run sh -c 'ln -sf /opt/rust/cargo/bin/* /usr/local/bin/ && chmod -R a+rX /opt/rust'
  printf 'export RUSTUP_HOME=/opt/rust/rustup\n' | run tee /etc/profile.d/rustup.sh >/dev/null
}

install_flutter() {
  needs_apt || return 0
  apt_update; apt_install xz-utils zip unzip libglu1-mesa git
  # The flutter tool writes into its own folder, so agents get a copy in the
  # sandbox's shared cache (writable by their commands), you one of your own.
  # It goes on the commands' PATH only, never on the server's.
  sb=$DATA/sandbox
  run install -d -m 700 -o xhaos -g xhaos "$sb" "$sb/home"
  flutter_at() {
    if xtest -d "$2/.git"; then as_user "$1" env HOME="$3" "$2/bin/flutter" upgrade >/dev/null
    else as_user "$1" git clone -q --depth 1 -b stable https://github.com/flutter/flutter.git "$2"
    fi
    as_user "$1" env HOME="$3" "$2/bin/flutter" --disable-analytics >/dev/null 2>&1 || true
    as_user "$1" env HOME="$3" "$2/bin/flutter" precache --universal >/dev/null
  }
  say "  Flutter (stable, github.com/flutter/flutter) for the agents"
  flutter_at xhaos "$sb/flutter" "$sb/home"
  if [ -n "$ME" ]; then
    mh=$(getent passwd "$ME" | cut -d: -f6)
    say "  …and for you ($ME) in ~/.local/flutter"
    as_user "$ME" mkdir -p "$mh/.local"
    flutter_at "$ME" "$mh/.local/flutter" "$mh"
    # shellcheck disable=SC2016 # written literally: the shell expands it at login
    grep -q '.local/flutter/bin' "$mh/.profile" 2>/dev/null || printf 'export PATH="$HOME/.local/flutter/bin:$PATH"\n' | as_user "$ME" tee -a "$mh/.profile" >/dev/null
  fi
}

install_browsers() {
  needs_apt || return 0
  [ "$ARCH" = amd64 ] || { say "  Skipped: Google Chrome is only built for amd64."; return 0; }
  run install -d -m 755 /etc/apt/keyrings
  curl -fsSL https://dl.google.com/linux/linux_signing_key.pub | run gpg --dearmor --yes -o /etc/apt/keyrings/google-chrome.gpg
  echo "deb [arch=amd64 signed-by=/etc/apt/keyrings/google-chrome.gpg] https://dl.google.com/linux/chrome/deb/ stable main" | run tee /etc/apt/sources.list.d/google-chrome.list >/dev/null
  run curl -fsSL -o /etc/apt/keyrings/packages.mozilla.org.asc https://packages.mozilla.org/apt/repo-signing-key.gpg
  echo "deb [signed-by=/etc/apt/keyrings/packages.mozilla.org.asc] https://packages.mozilla.org/apt mozilla main" | run tee /etc/apt/sources.list.d/mozilla.list >/dev/null
  printf 'Package: *\nPin: origin packages.mozilla.org\nPin-Priority: 1000\n' | run tee /etc/apt/preferences.d/mozilla >/dev/null
  apt_updated=no; apt_update
  apt_install google-chrome-stable firefox fonts-liberation fonts-noto-color-emoji xvfb
  if has npx; then say "  Playwright's system libraries"; run npx -y playwright@latest install-deps chromium firefox >/dev/null
  else say "  (Playwright's libraries need Node.js: install the dev tools, then re-run with --with browsers.)"
  fi
  gv=$(curl -fsSL https://api.github.com/repos/mozilla/geckodriver/releases/latest | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -n 1)
  curl -fsSL "https://github.com/mozilla/geckodriver/releases/download/$gv/geckodriver-$gv-linux64.tar.gz" | tar -xz -C "$TMP" geckodriver
  run install -m 755 "$TMP/geckodriver" /usr/local/bin/geckodriver
}

install_podman() {
  needs_apt || return 0
  [ -n "$ME" ] || { say "  Skipped: rootless Podman is set up for the user running the installer (run it as yourself, with sudo)."; return 0; }
  apt_update; apt_install podman uidmap passt slirp4netns fuse-overlayfs
  grep -q "^$ME:" /etc/subuid || run usermod --add-subuids 100000-165535 "$ME"
  grep -q "^$ME:" /etc/subgid || run usermod --add-subgids 100000-165535 "$ME"
  run loginctl enable-linger "$ME"
  uid=$(id -u "$ME")
  for _ in 1 2 3 4 5 6 7 8 9 10; do [ -S "/run/user/$uid/bus" ] && break; sleep 0.5; done
  as_user "$ME" env XDG_RUNTIME_DIR="/run/user/$uid" DBUS_SESSION_BUS_ADDRESS="unix:path=/run/user/$uid/bus" systemctl --user enable --now podman.socket >/dev/null 2>&1 || say "  (Start Podman's socket later: systemctl --user enable --now podman.socket)"
  ca=x86_64; [ "$ARCH" = arm64 ] && ca=aarch64
  curl -fsSL -o "$TMP/docker-compose" "https://github.com/docker/compose/releases/latest/download/docker-compose-linux-$ca"
  curl -fsSL -o "$TMP/docker-compose.sha256" "https://github.com/docker/compose/releases/latest/download/docker-compose-linux-$ca.sha256"
  (cd "$TMP" && sed "s# .*# docker-compose#" docker-compose.sha256 | sha256sum -c --status) || die "Docker Compose checksum mismatch"
  run install -m 755 "$TMP/docker-compose" /usr/local/bin/docker-compose
  mh=$(getent passwd "$ME" | cut -d: -f6)
  # shellcheck disable=SC2016 # written literally: the shell expands it at login
  grep -q 'podman/podman.sock' "$mh/.profile" 2>/dev/null || printf 'export DOCKER_HOST=unix://$XDG_RUNTIME_DIR/podman/podman.sock\n' | as_user "$ME" tee -a "$mh/.profile" >/dev/null
}

# The Whisper large-v3-turbo model, int8, in faster-whisper's format, pinned
# to a commit; checked file by file (MIT license).
MODEL_BASE=${XHAOS_MODEL_BASE:-https://huggingface.co/mukowaty/faster-whisper-int8/resolve/37ef4fc3b1b4af933c6b8db61f93d54694993699/faster-whisper-large-v3-turbo-int8}
MODEL_FILES="2caaf13921eded3ac31420512b2a253941e3fdf95abcc71c2299a4c836e63862 model.bin
b0253ea6c0d3bea6b1e19e91a02acfd3b53f4467362efcb5a3e6b16c9b3a9b7e config.json
297b13372ac43916285644fb9687add3cc62ee2a1adb60da3dc25cc94c1871fd tokenizer.json
c69260f2ab26d659b7c398f9a2b2b48ed0df16c3b47d7326782fd9cba71690c1 vocabulary.json
7ccc62c6f2765af1f3b46c00c9b5894426835a05021c8b9c01eecb6dfb542711 preprocessor_config.json"
# fetch_model downloads the files that are missing or wrong, then checks all.
fetch_model() {
  run install -d -m 755 -o xhaos -g xhaos "$DICT" "$DICT/models" "$MODEL_DIR"
  printf '%s\n' "$MODEL_FILES" | while read -r sum file; do
    if xtest -f "$MODEL_DIR/$file" && [ "$(xsum "$MODEL_DIR/$file")" = "$sum" ]; then continue; fi
    say "  downloading $file"
    as_user xhaos curl -fL --retry 3 -C - -s -o "$MODEL_DIR/$file.part" "$MODEL_BASE/$file" || die "model download failed: $file"
    [ "$(xsum "$MODEL_DIR/$file.part")" = "$sum" ] || { run rm -f "$MODEL_DIR/$file.part"; die "model checksum mismatch: $file"; }
    as_user xhaos mv "$MODEL_DIR/$file.part" "$MODEL_DIR/$file"
  done
}

# sync_stt: the sidecar in the xhaos folder is this release's. A change is
# noted, so the warm service restarts with the new code.
sync_stt() {
  [ -f "$NEW/dictation/stt.py" ] || return 0
  if ! run cmp -s "$NEW/dictation/stt.py" "$DICT/stt.py" 2>/dev/null; then
    run install -m 644 -o xhaos -g xhaos "$NEW/dictation/stt.py" "$DICT/stt.py"
    touch "$TMP/dictation-changed"
  fi
}

install_dictation() {
  needs_apt || return 0
  apt_update; apt_install python3 python3-venv
  [ -f "$NEW/dictation/stt.py" ] || die "this release has no dictation sidecar (dictation/stt.py)"
  run install -d -m 755 -o xhaos -g xhaos "$DICT"
  say "  faster-whisper (PyPI) in a virtualenv, $DICT/venv"
  xtest -x "$DICT/venv/bin/python" || as_user xhaos python3 -m venv "$DICT/venv"
  as_user xhaos "$DICT/venv/bin/pip" install -q --disable-pip-version-check --retries 8 --timeout 60 "faster-whisper==1.2.1"
  sync_stt
  say "  Whisper large-v3-turbo (Hugging Face, 823 MB, checked file by file)"
  fetch_model
}

# The command classifier's pins: llama.cpp's prebuilt CPU build for Ubuntu
# (MIT license), tag b12110 (a nightly, commit cd959bae99ff4bed22bef2604f45241c09bbb8c8),
# one tarball per CPU, checked before it is unpacked; and the Qwen2.5-Coder
# 3B Instruct model, Q4_K_M GGUF (Apache-2.0), pinned to a commit.
LLAMA_BASE=${XHAOS_LLAMA_BASE:-https://github.com/ggml-org/llama.cpp/releases/download/$LLAMA_TAG}
LLAMA_X64_SUM=368227edcc229be5f9bed16a2223d79b5e41d0ac2e19bcf5825e82291c060e55
LLAMA_ARM64_SUM=4758b51335e37b4346251f2687d64841ff1c07ecb27fc46323945bb2ec9c44d2
CLS_MODEL_BASE=${XHAOS_CLASSIFIER_MODEL_BASE:-https://huggingface.co/Qwen/Qwen2.5-Coder-3B-Instruct-GGUF/resolve/f74adce6aa16316c625447af059dbebe4983757c}
CLS_MODEL_SUM=724fb256bec1ff062b2f65e4569e871ad2e95ab2a3989723d1769c54294730b7

# llama_ok "SUM NAME": the unpacked llama.cpp folder came from that tarball and
# every file in it still matches the list written when it was unpacked.
llama_ok() {
  xtest -x "$LLAMA_DIR/llama-server" && xtest -f "$LLAMA_SUMS" || return 1
  [ "$(run sed -n 1p "$LLAMA_SUMS")" = "# $1" ] || return 1
  # shellcheck disable=SC2016 # expanded by the inner shell
  as_user xhaos sh -c 'cd "$1" && sha256sum -c --quiet --strict --status "$2"' sh "$LLAMA_DIR" "$LLAMA_SUMS"
}

install_classifier() {
  case $ARCH in
    amd64) lname=llama-$LLAMA_TAG-bin-ubuntu-x64.tar.gz lsum=$LLAMA_X64_SUM ;;
    *) lname=llama-$LLAMA_TAG-bin-ubuntu-arm64.tar.gz lsum=$LLAMA_ARM64_SUM ;;
  esac
  run install -d -m 755 -o xhaos -g xhaos "$CLS" "$CLS/models"
  say "  llama.cpp $LLAMA_TAG (github.com/ggml-org/llama.cpp, $lname) in $LLAMA_DIR"
  if llama_ok "$lsum $lname"; then
    say "  already unpacked and checked"
  else
    tgz=$CLS/$lname.part
    if [ "$(xsum "$tgz")" != "$lsum" ]; then
      as_user xhaos curl -fL --retry 3 -C - -s -o "$tgz" "$LLAMA_BASE/$lname" || die "llama.cpp download failed: $lname"
      [ "$(xsum "$tgz")" = "$lsum" ] || { run rm -f "$tgz"; die "llama.cpp checksum mismatch: $lname"; }
    fi
    # Unpacked whole with tar, beside the old folder, then swapped in: its
    # libraries are symlinks found through RUNPATH=$ORIGIN, so it stays together.
    run rm -rf "$CLS/.unpack"
    as_user xhaos mkdir "$CLS/.unpack"
    as_user xhaos tar -xzf "$tgz" -C "$CLS/.unpack"
    new=$CLS/.unpack/llama-$LLAMA_TAG
    xtest -x "$new/llama-server" || die "the llama.cpp tarball has no llama-$LLAMA_TAG/llama-server"
    # shellcheck disable=SC2016 # expanded by the inner shell
    as_user xhaos sh -c 'cd "$1" && { printf "# %s\n" "$2"; find . -type f -exec sha256sum {} +; } >"$3"' sh "$new" "$lsum $lname" "$CLS/.unpack/sums"
    run rm -rf "$LLAMA_DIR"
    as_user xhaos mv "$new" "$LLAMA_DIR"
    as_user xhaos mv "$CLS/.unpack/sums" "$LLAMA_SUMS"
    run rm -rf "$CLS/.unpack" "$tgz"
    say "  unpacked and checked"
    touch "$TMP/classifier-changed"
  fi
  # llama-server needs libgomp and OpenSSL's libraries besides the C++ runtime.
  if ! as_user xhaos "$LLAMA_DIR/llama-server" --version >/dev/null 2>&1; then
    if [ "$APT" = yes ]; then apt_update; apt_install libgomp1 openssl; fi
    out=$(as_user xhaos "$LLAMA_DIR/llama-server" --version 2>&1) || die "llama-server does not run here: $(printf '%s' "$out" | tail -n 3)"
  fi
  say "  Qwen2.5-Coder 3B Instruct, Q4_K_M (Hugging Face, 2.1 GB, checked) in $CLS/models"
  if xtest -f "$CLS_MODEL" && [ "$(xsum "$CLS_MODEL")" = "$CLS_MODEL_SUM" ]; then
    say "  already downloaded and checked"
  else
    say "  downloading $CLS_MODEL_FILE"
    as_user xhaos curl -fL --retry 3 -C - -s -o "$CLS_MODEL.part" "$CLS_MODEL_BASE/$CLS_MODEL_FILE" || die "model download failed: $CLS_MODEL_FILE (re-run to resume)"
    [ "$(xsum "$CLS_MODEL.part")" = "$CLS_MODEL_SUM" ] || { run rm -f "$CLS_MODEL.part"; die "model checksum mismatch: $CLS_MODEL_FILE"; }
    as_user xhaos mv "$CLS_MODEL.part" "$CLS_MODEL"
    touch "$TMP/classifier-changed"
  fi
}

# classifier_remove HEADER: how to delete the classifier's files (never done
# on its own).
classifier_remove() {
  say "  $1"
  say "    sudo rm -f $CLS_UNIT"
  say "    sudo systemctl daemon-reload"
  say "    sudo rm -rf $CLS"
}

# part NAME INSTALLED DEFAULT DESCRIPTION: install or update an optional part.
# --with NAME installs or updates it without asking; --without NAME skips it;
# an installed part is otherwise left alone. A part not installed yet is
# offered on a first install, and on updates only to someone at the
# terminal: an unattended update never starts a new download on its own.
# Each part runs on its own: if it fails, the installer says so and goes on.
part() {
  case $WITHOUT in *",$1,"*) say "$1: skipped (--without)"; return 0 ;; esac
  case $WITH in
    *",$1,"*) ;;
    *)
      if [ "$2" = yes ]; then say "$1: installed (update it with --with $1)"; return 0; fi
      case $SAVED_PARTS in *",$1,"*)
        SAVED_OFF="$SAVED_OFF $1"
        say "$1: not installed (the saved setting is no; add it with --with $1)"; return 0 ;;
      esac
      if [ "$FIRST" = no ] && [ "$YES" = no ] && [ -z "$TTY" ]; then
        UNDECIDED="$UNDECIDED $1 "
        say "$1: not installed (add it with --with $1)"; return 0
      fi
      want "$1" "$4" "$3" || return 0 ;;
  esac
  # Not in an if: there, shells ignore set -e even inside the subshell, and a
  # failed step would be skipped instead of ending the part.
  set +e
  (set -e; "install_$1")
  rc=$?
  set -e
  if [ "$rc" -eq 0 ]; then
    eval "$(printf '%s' "$1" | tr '[:lower:]' '[:upper:]')=yes"
  else
    UNDECIDED="$UNDECIDED $1 "
    say "  $1 failed (above); the rest of the installation goes on. Re-run with --with $1 to try again."
  fi
}

step "Optional parts"
part devtools "$DEVTOOLS" n "Build tools and languages: gcc, make, cmake, Go, Node.js (through n), Rust (rustup).
  So agents can build and test projects. From Ubuntu's apt, go.dev, nodejs.org and rust-lang.org."
part flutter "$FLUTTER" n "Flutter and Dart (stable).
  For Flutter projects; agents get a copy their sandboxed commands can use. From github.com/flutter/flutter."
part browsers "$BROWSERS" n "Google Chrome and Firefox (not snaps), their WebDriver drivers, and Playwright's system libraries.
  For headless UI tests by agents. From Google's and Mozilla's apt repositories and GitHub (geckodriver)."
part podman "$PODMAN" n "Rootless Podman with Docker Compose.
  To run compose.yaml / docker-compose.yml stacks as your user (not for agents). From Ubuntu's apt and GitHub (checksum verified)."
part dictation "$DICTATION" y "Speech dictation: talk instead of type, transcribed on this server (nothing leaves it).
  The speech model stays loaded in a service on this server (xhaos-dictation, on a private socket), so a take does not wait for it to load.
  Downloads faster-whisper (PyPI, ~470 MB) and the Whisper large-v3-turbo model (Hugging Face, 823 MB, MIT license)."
# The warm service follows the part: on when dictation is installed, unless
# --without dictation turned it off (kept in $CONF, so a re-run keeps it off).
case $WITHOUT in *",dictation,"*) DICTATION_SERVICE=no ;; esac
if [ "$DICTATION" = yes ]; then
  case $WITH in *",dictation,"*) DICTATION_SERVICE=yes ;; esac
  [ -n "$DICTATION_SERVICE" ] || DICTATION_SERVICE=yes  # a dictation part just installed
fi
WARM=no
if [ "$DICTATION" = yes ] && [ "$DICTATION_SERVICE" = yes ]; then WARM=yes; fi
# The classifier model is on by default, and --yes adds it too (2.1 GB, and
# about 3.7 GB of RAM while it runs); --without classifier skips it.
part classifier "$CLASSIFIER" y "Command classifier model (on by default; answer n or use --without classifier to skip it).
  Xhaos's built-in list of build, test and lint commands already runs those without asking, with no model (on by default; Settings → Tools → Commands turns it off).
  This adds a small model on this server for the long tail: commands the list does not match, for agents on auto review.
  Dangerous commands still ask, and nothing leaves the server.
  Downloads llama.cpp $LLAMA_TAG (GitHub, ~20 MB, MIT license) and Qwen2.5-Coder 3B Instruct Q4_K_M (Hugging Face, 2.1 GB, Apache-2.0),
  both checked against pinned SHA-256 sums; runs as the service xhaos-classifier, on a socket only Xhaos can reach."
case $WITHOUT in *",classifier,"*)
  if [ "$CLASSIFIER" = yes ]; then
    say "  It stays installed and on: $CLS ($(run du -sh "$CLS" 2>/dev/null | cut -f1)), service xhaos-classifier."
    say "  Turn it off: Settings → Tools → Commands (server-wide), or set CLASSIFIER='no' in $CONF and re-run this installer"
    say "  (that drops -classifier-url from Xhaos's service and stops xhaos-classifier)."
    classifier_remove "Delete it: turn it off with CLASSIFIER='no' and a re-run as above, then:"
  fi ;;
esac
# An installed sidecar follows the release it came with.
if [ "$DICTATION" = yes ]; then sync_stt; fi

# ---- the service ---------------------------------------------------------------

step "The service"
run install -d -m 755 "$CONF_DIR"
# q VALUE: VALUE quoted for the settings file (a shell file).
q() { printf "'%s'" "$(printf '%s' "$1" | sed "s/'/'\\\\''/g")"; }
# conf_part PART VALUE NAME: the settings line of an optional part. An undecided
# part gets no line unless it is yes, so the next run asks about it again.
conf_part() {
  case $UNDECIDED in *" $1 "*)
    case $SAVED_PARTS in *",$1,"*) ;; *) [ "$2" = yes ] || return 0 ;; esac ;;
  esac
  printf "%s='%s'\n" "$3" "$2"
}

# Never a folder sandboxed commands can write (the cache's Flutter is one):
# the server would run what a command planted there. Commands find Flutter
# on their own PATH (the sandbox adds it).
path="/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
# extra_lines SECTION: the kept lines of that section ("[Service]").
extra_lines() {
  [ -n "$EXTRA_UNIT_LINES" ] || return 0
  printf '%s\n' "$EXTRA_UNIT_LINES" | while IFS= read -r k_e; do
    case $k_e in "$1 "*) printf '%s\n' "${k_e#"$1 "}" ;; esac
  done
}
# extra_sections: kept lines of sections the installer does not write.
extra_sections() {
  [ -n "$EXTRA_UNIT_LINES" ] || return 0
  printf '%s\n' "$EXTRA_UNIT_LINES" | sed -n 's/^\(\[[^]]*\]\) .*/\1/p' | awk '!seen[$0]++' | while IFS= read -r k_s; do
    case $k_s in "[Unit]"|"[Service]"|"[Install]") continue ;; esac
    printf '\n%s\n' "$k_s"
    extra_lines "$k_s"
  done
}
# build_unit: Xhaos's service file, in $TMP/xhaos.service (and its flags in $flags).
build_unit() {
  flags="-db $DATA/xhaos.db -sandbox on"
  [ -n "$PUBLIC_HOST" ] && flags="$flags -public-host $PUBLIC_HOST"
  [ -n "$TRUSTED_PROXY" ] && flags="$flags -trusted-proxy $TRUSTED_PROXY"
  [ -n "$NODE_URL" ] && flags="$flags -node-url $NODE_URL"
  if [ "$DICTATION" = yes ]; then
    flags="$flags -dictation-cmd $DICT/venv/bin/python -dictation-model $MODEL_DIR -dictation-args \"$DICT/stt.py {wav} --model {model} --language={language} --prompt={prompt}\""
  fi
  [ "$WARM" = yes ] && flags="$flags -dictation-url unix:$DICT_SOCK"
  [ "$CLASSIFIER" = yes ] && flags="$flags -classifier-url unix:$CLS_SOCK"
  [ -n "$EXTRA_ARGS" ] && flags="$flags $EXTRA_ARGS"
  {
    printf '%s\n' "$MARK"
    printf '[Unit]\nDescription=Xhaos agent workspace\nAfter=network-online.target\nWants=network-online.target\n'
    # Wanted, not required: Xhaos starts even if the classifier fails (commands then ask).
    [ "$CLASSIFIER" = yes ] && printf 'Wants=xhaos-classifier.service\nAfter=xhaos-classifier.service\n'
    [ "$WARM" = yes ] && printf 'Wants=xhaos-dictation.service\nAfter=xhaos-dictation.service\n'
    extra_lines "[Unit]"
    printf '\n'
    printf '[Service]\nUser=xhaos\nGroup=xhaos\nWorkingDirectory=%s\nUMask=0002\n' "$HOME_DIR"
    printf 'Environment=WAILS_SERVER_HOST=%s\nEnvironment=WAILS_SERVER_PORT=%s\nEnvironment=PATH=%s\n' "$LISTEN" "$PORT" "$path"
    [ "$DEVTOOLS" = yes ] && printf 'Environment=RUSTUP_HOME=/opt/rust/rustup\n'
    printf 'ExecStart=%s %s\nRestart=on-failure\n' "$BIN" "$flags"
    printf '# Hardening that leaves the sandbox working.\nProtectSystem=strict\nReadWritePaths=%s %s\n' "$HOME_DIR" "$PROJECTS"
    printf 'PrivateTmp=yes\nProtectKernelTunables=yes\nProtectControlGroups=yes\nRestrictSUIDSGID=yes\n'
    extra_lines "[Service]"
    printf '\n[Install]\nWantedBy=multi-user.target\n'
    extra_lines "[Install]"
    extra_sections
  } >"$TMP/xhaos.service"
}

# installer_item ITEM: a flag this installer (or an older one) writes itself,
# from the optional parts; it follows them, so it is not kept on its own.
installer_item() {
  case "$(item_name "$1") $(item_value "$1")" in
    "db $DATA/xhaos.db"|"sandbox on"|"dictation-cmd $DICT/venv/bin/python"|"dictation-model $MODEL_DIR"|\
    "dictation-args $DICT/stt.py {wav} --model {model} --language={language} --prompt={prompt}"|\
    "dictation-url unix:$DICT_SOCK"|"dictation-url http://127.0.0.1:8190"|\
    "classifier-url unix:$CLS_SOCK"|"classifier-url http://127.0.0.1:8189") return 0 ;;
  esac
  return 1
}
# installer_line LINE: a line this installer (or an older one) writes itself.
installer_line() {
  case $1 in
    "[Unit] Description=Xhaos agent workspace"|"[Unit] After=network-online.target"|"[Unit] Wants=network-online.target"|\
    "[Unit] Wants=xhaos-classifier.service"|"[Unit] After=xhaos-classifier.service"|\
    "[Unit] Wants=xhaos-dictation.service"|"[Unit] After=xhaos-dictation.service"|\
    "[Service] User=xhaos"|"[Service] Group=xhaos"|"[Service] WorkingDirectory=$HOME_DIR"|"[Service] UMask=0002"|\
    "[Service] Environment=PATH=$path"|"[Service] Environment=PATH=$path:$DATA/sandbox/flutter/bin"|\
    "[Service] Environment=RUSTUP_HOME=/opt/rust/rustup"|"[Service] Restart=on-failure"|"[Service] ProtectSystem=strict"|\
    "[Service] PrivateTmp=yes"|"[Service] ProtectKernelTunables=yes"|"[Service] ProtectControlGroups=yes"|\
    "[Service] RestrictSUIDSGID=yes"|"[Install] WantedBy=multi-user.target") return 0 ;;
  esac
  return 1
}
# keep_hand_edits: what the service file has that the new one would drop, and
# that is no setting of the installer's, is kept: flags in EXTRA_ARGS (after
# the installer's, in their order), lines in EXTRA_UNIT_LINES (at the end of
# their section), both saved in install.conf.
keep_hand_edits() {
  unit_lines "$TMP/xhaos.service" >"$TMP/new.lines"
  sed -n 's/^\[Service\] ExecStart=//p' "$TMP/new.lines" | tail -n 1 | exec_items | sed 1d >"$TMP/new.items"
  k_kept=no
  while IFS= read -r k_it; do
    if grep -qxF -e "$k_it" "$TMP/new.items"; then continue; fi
    case $(item_name "$k_it") in public-host|trusted-proxy|node-url) continue ;; esac
    if installer_item "$k_it"; then continue; fi
    EXTRA_ARGS="${EXTRA_ARGS:+$EXTRA_ARGS }$k_it"; k_kept=yes
    say "Warning: kept $k_it in Xhaos's flags: $UNIT has it, and the installer does not set it. Saved to $CONF (EXTRA_ARGS)."
  done <"$TMP/old.items"
  while IFS= read -r k_l; do
    k_sec="${k_l%%] *}]" k_body=${k_l#*] }
    case $k_body in
      ExecStart=*) continue ;;
      ReadWritePaths=*)
        # Its folders are projects folders (above); anything else is kept.
        k_odd=$(printf '%s\n' "${k_body#ReadWritePaths=}" | tr '\t' ' ' | tr ' ' '\n' | grep -v '^/' | grep -v '^$' | tr '\n' ' ' | sed 's/ $//')
        [ -n "$k_odd" ] || continue
        k_body="ReadWritePaths=$k_odd" k_l="$k_sec ReadWritePaths=$k_odd" ;;
      Environment=*)
        case $(env_assign "${k_body#Environment=}") in WAILS_SERVER_HOST=*|WAILS_SERVER_PORT=*) continue ;; esac ;;
    esac
    if grep -qxF -e "$k_l" "$TMP/new.lines"; then continue; fi
    if installer_line "$k_l"; then continue; fi
    if [ "$k_sec" = "[]" ]; then say "Warning: dropped $k_body from $UNIT: it is outside any [Section]."; continue; fi
    EXTRA_UNIT_LINES="${EXTRA_UNIT_LINES:+$EXTRA_UNIT_LINES$NL}$k_l"; k_kept=yes
    say "Warning: kept the line $k_body in $k_sec: $UNIT has it, and the installer does not write it. Saved to $CONF (EXTRA_UNIT_LINES)."
  done <"$TMP/old.lines"
  if [ "$k_kept" = yes ]; then
    say "(Edit EXTRA_ARGS and EXTRA_UNIT_LINES in $CONF to change or drop them.)"
    build_unit
  fi
}

build_unit
if [ "$UNIT_KIND" = hand ] || [ "$UNIT_KIND" = edited ]; then keep_hand_edits; fi

{
  printf '# Xhaos installer settings: edit, then re-run install.sh to apply.\n'
  printf 'PROJECTS=%s\nPUBLIC_HOST=%s\nTRUSTED_PROXY=%s\nLISTEN=%s\nPORT=%s\n' "$(q "$PROJECTS")" "$(q "$PUBLIC_HOST")" "$(q "$TRUSTED_PROXY")" "$(q "$LISTEN")" "$(q "$PORT")"
  conf_part devtools "$DEVTOOLS" DEVTOOLS
  conf_part flutter "$FLUTTER" FLUTTER
  conf_part browsers "$BROWSERS" BROWSERS
  conf_part podman "$PODMAN" PODMAN
  conf_part dictation "$DICTATION" DICTATION
  conf_part classifier "$CLASSIFIER" CLASSIFIER
  printf "DICTATION_SERVICE='%s'\n" "$DICTATION_SERVICE"
  printf '# The public HTTPS address nodes connect to (docs/nodes.md); empty: https:// and PUBLIC_HOST.\n'
  printf 'NODE_URL=%s\n' "$(q "$NODE_URL")"
  printf '# More flags for Xhaos (ExecStart syntax), and more lines for its service file, one per\n'
  printf '# line as "[Section] Key=value"; hand edits of the service file are kept here.\n'
  printf 'EXTRA_ARGS=%s\nEXTRA_UNIT_LINES=%s\n' "$(q "$EXTRA_ARGS")" "$(q "$EXTRA_UNIT_LINES")"
} > "$TMP/install.conf"
run install -m 644 "$TMP/install.conf" "$CONF"

# show_diff OLD NEW: what changes in a service file.
show_diff() {
  if has diff; then diff -u -L "$1 (now)" -L "$1 (new)" "$1" "$2" | sed 's/^/  /'
  else say "  (no diff program here; the new file is $2 until it is installed)"
  fi
}
# backup_name NAME: NAME, or NAME-1, NAME-2... when it is taken.
backup_name() {
  k_b=$1 k_i=1
  while [ -e "$k_b" ]; do k_b=$1-$k_i; k_i=$((k_i + 1)); done
  printf '%s' "$k_b"
}
# put_unit NEW DEST: installs a service file of the installer's; a change is
# shown first, the old file kept beside it. PUT says whether it changed.
put_unit() {
  PUT=no
  if cmp -s "$1" "$2" 2>/dev/null; then return 0; fi
  if [ -f "$2" ]; then
    say "Changes to $2:"
    show_diff "$2" "$1"
    k_b=$(backup_name "$2.bak-$STAMP")
    run cp -p "$2" "$k_b"; say "The old one is kept as $k_b."
  fi
  run install -m 644 "$1" "$2"; run systemctl daemon-reload; PUT=yes
}

# The classifier's service, set up before Xhaos's (which wants it).
if [ "$CLASSIFIER" = yes ]; then
  # --load-mode none: the model in the process's own memory, not a file mapping the kernel drops while the
  # classifier sits idle (measured 2026-11-27 on a VPS: 1.2 tok/s on the first request after hours idle, 14-16
  # warm). -np 2: a verdict never queues behind the background "why" request. -t 4: 8 threads on shared
  # VPS cores were slower and less steady.
  cls_cmd="$LLAMA_DIR/llama-server --host $CLS_SOCK -m $CLS_MODEL -t 4 -c 4096 -np 2 --load-mode none"
  {
    printf '%s\n' "$MARK"
    printf '[Unit]\nDescription=Xhaos command classifier (llama.cpp server, private Unix socket)\n\n'
    printf '[Service]\nUser=xhaos\nGroup=xhaos\nWorkingDirectory=%s\n' "$CLS"
    printf '# It logs "no API key is set and CORS allows all origins" at start: expected,\n'
    printf '# it listens only on a Unix socket in %s (0700, the xhaos user), for Xhaos.\n' "$CLS_RUN"
    printf 'RuntimeDirectory=%s\nRuntimeDirectoryMode=0700\n' "${CLS_RUN#/run/}"
    printf 'ExecStart=%s\nRestart=on-failure\n' "$cls_cmd"
    printf 'ProtectSystem=strict\nReadWritePaths=%s\nPrivateTmp=yes\nNoNewPrivileges=yes\n' "$CLS"
    printf 'ProtectKernelTunables=yes\nProtectControlGroups=yes\nRestrictSUIDSGID=yes\n\n[Install]\nWantedBy=multi-user.target\n'
  } > "$TMP/xhaos-classifier.service"
  if [ "$SYSTEMD" = no ]; then
    run install -m 644 "$TMP/xhaos-classifier.service" "$CONF_DIR/xhaos-classifier.service.example"
    say "No systemd here: start the classifier yourself, as the xhaos user, before Xhaos:"
    say "  sudo install -d -o xhaos -g xhaos -m 700 $CLS_RUN && sudo -u xhaos rm -f $CLS_SOCK && sudo -u xhaos $cls_cmd"
  else
    cls_changed=no
    [ -f "$TMP/classifier-changed" ] && cls_changed=yes
    put_unit "$TMP/xhaos-classifier.service" "$CLS_UNIT"
    [ "$PUT" = no ] || cls_changed=yes
    if ! systemctl is-enabled xhaos-classifier >/dev/null 2>&1 || ! systemctl is-active xhaos-classifier >/dev/null 2>&1; then
      run systemctl enable --now xhaos-classifier; say "Classifier started ($CLS_SOCK; it loads its model in a few seconds)."
    elif [ "$cls_changed" = yes ]; then
      run systemctl restart xhaos-classifier; say "Classifier restarted."
    fi
  fi
elif [ -f "$CLS_UNIT" ] || [ -n "$(run find "$CLS" -mindepth 1 ! -path "$CLS/models" 2>/dev/null | head -n 1)" ]; then
  # Off in $CONF, but here: stopped, never deleted.
  if [ "$SYSTEMD" = yes ] && [ -f "$CLS_UNIT" ] && { systemctl is-enabled xhaos-classifier >/dev/null 2>&1 || systemctl is-active xhaos-classifier >/dev/null 2>&1; }; then
    run systemctl disable --now xhaos-classifier; say "Stopped and disabled the classifier service (CLASSIFIER='no' in $CONF)."
  fi
  say "The classifier is not on, but its files are here: $CLS ($(run du -sh "$CLS" 2>/dev/null | cut -f1))."
  classifier_remove "Delete them (nothing is deleted on its own):"
fi

# The dictation service, set up before Xhaos's (which wants it). Its model
# loads in a few seconds; takes wait for it only the first time.
if [ "$WARM" = yes ]; then
  {
    printf '%s\n' "$MARK"
    printf '[Unit]\nDescription=Xhaos dictation (speech model loaded once, private Unix socket)\n\n'
    printf '[Service]\nUser=xhaos\nGroup=xhaos\nWorkingDirectory=%s\n' "$DICT"
    printf 'RuntimeDirectory=%s\nRuntimeDirectoryMode=0700\n' "${DICT_RUN#/run/}"
    printf '# Restart=always: if it stops, takes fall back to the command until it is back.\n'
    printf 'ExecStart=%s %s --serve --model %s --socket %s\nRestart=always\nRestartSec=5\n' "$DICT/venv/bin/python" "$DICT/stt.py" "$MODEL_DIR" "$DICT_SOCK"
    printf 'ProtectSystem=strict\nPrivateTmp=yes\nNoNewPrivileges=yes\n'
    printf 'ProtectKernelTunables=yes\nProtectControlGroups=yes\nRestrictSUIDSGID=yes\n\n[Install]\nWantedBy=multi-user.target\n'
  } > "$TMP/xhaos-dictation.service"
  if [ "$SYSTEMD" = no ]; then
    run install -m 644 "$TMP/xhaos-dictation.service" "$CONF_DIR/xhaos-dictation.service.example"
    say "No systemd here: start the dictation service yourself, as the xhaos user, before Xhaos:"
    say "  sudo install -d -o xhaos -g xhaos -m 700 $DICT_RUN && sudo -u xhaos $DICT/venv/bin/python $DICT/stt.py --serve --model $MODEL_DIR --socket $DICT_SOCK"
  else
    dict_changed=no
    [ -f "$TMP/dictation-changed" ] && dict_changed=yes
    put_unit "$TMP/xhaos-dictation.service" "$DICT_UNIT"
    [ "$PUT" = no ] || dict_changed=yes
    if ! systemctl is-enabled xhaos-dictation >/dev/null 2>&1 || ! systemctl is-active xhaos-dictation >/dev/null 2>&1; then
      run systemctl enable --now xhaos-dictation; say "Dictation service started ($DICT_SOCK; it loads the speech model in a few seconds)."
    elif [ "$dict_changed" = yes ]; then
      run systemctl restart xhaos-dictation; say "Dictation service restarted."
    fi
  fi
elif [ -f "$DICT_UNIT" ] && grep -qF "$MARK" "$DICT_UNIT" 2>/dev/null; then
  # Off (--without dictation, or dictation not installed): stopped and its unit
  # removed. The sidecar, its venv and the model stay, and takes use the command.
  if [ "$SYSTEMD" = yes ]; then
    run systemctl disable --now xhaos-dictation >/dev/null 2>&1 || true
    run rm -f "$DICT_UNIT"; run systemctl daemon-reload
  fi
  say "Stopped and removed the dictation service (xhaos-dictation). Takes now start the sidecar per take, as before."
fi
if [ "$DICTATION" = yes ] && [ "$WARM" = no ] && [ "$DICTATION_SERVICE" = no ]; then
  say "dictation: the warm service is off (DICTATION_SERVICE='no' in $CONF). Turn it on with --with dictation."
fi

if [ "$SYSTEMD" = no ]; then
  run install -m 644 "$TMP/xhaos.service" "$CONF_DIR/xhaos.service.example"
  say "No systemd here (the service file it would use is $CONF_DIR/xhaos.service.example)."
  say "Start Xhaos yourself, as the xhaos user:"
  say "  sudo -u xhaos env WAILS_SERVER_HOST=$LISTEN WAILS_SERVER_PORT=$PORT $BIN $flags"
else
  UNIT_CHANGED=no
  if [ -f "$UNIT" ] && ! cmp -s "$TMP/xhaos.service" "$UNIT"; then
    say "Changes to $UNIT:"
    show_diff "$UNIT" "$TMP/xhaos.service"
    # A changed service file is kept beside it; a hand-made one as .bak.
    bak=$(backup_name "$UNIT.bak-$STAMP")
    if [ "$UNIT_KIND" = hand ]; then
      say "$UNIT was written by hand. The installer manages it from now on (settings in $CONF)."
      [ -e "$UNIT.bak" ] || bak=$UNIT.bak
      if ! ask "  Replace it with the managed one?" y; then say "  Kept; the service file is not updated."; UNIT_CHANGED=skip; fi
    fi
    if [ "$UNIT_CHANGED" != skip ]; then run cp -p "$UNIT" "$bak"; say "The old one is kept as $bak."; fi
  fi
  if [ "$UNIT_CHANGED" != skip ] && ! cmp -s "$TMP/xhaos.service" "$UNIT" 2>/dev/null; then
    run install -m 644 "$TMP/xhaos.service" "$UNIT"; run systemctl daemon-reload; UNIT_CHANGED=yes
  fi
  # What this run wrote, so the next one tells a hand edit from a settings change.
  if [ "$UNIT_CHANGED" != skip ]; then
    sha256sum <"$TMP/xhaos.service" | cut -c1-64 >"$TMP/xhaos.service.sha256"
    cmp -s "$TMP/xhaos.service.sha256" "$UNIT_SUM" 2>/dev/null || run install -m 644 "$TMP/xhaos.service.sha256" "$UNIT_SUM"
  fi
  # The running service may be older than the binary even when this run did not
  # change it (an earlier install that was not restarted): compare the program
  # it runs (/proc keeps a replaced one readable) with the installed one.
  STALE=no
  pid=$(systemctl show -p MainPID --value xhaos 2>/dev/null || echo 0)
  if [ -n "$pid" ] && [ "$pid" != 0 ] && ! run cmp -s "/proc/$pid/exe" "$BIN"; then
    STALE=yes
    say "The running Xhaos is an older build than the installed $NEW_VERSION."
  fi
  if [ "$FIRST" = yes ] || ! systemctl is-enabled xhaos >/dev/null 2>&1; then
    if ask "Start Xhaos now (and at every boot)?" y; then run systemctl enable --now xhaos; say "Started."; fi
  elif [ "$CHANGED" = yes ] || [ "$UNIT_CHANGED" = yes ] || [ "$STALE" = yes ]; then
    if [ "$RESTART" = no ]; then say "Restart Xhaos when convenient: sudo systemctl restart xhaos"
    elif ask "Restart Xhaos now? It pauses running agents and locks every workspace until someone signs in." y; then
      run systemctl restart xhaos; say "Restarted."
    else say "Not restarted: run sudo systemctl restart xhaos when convenient."
    fi
  fi
fi

step "Done"
say "Xhaos $NEW_VERSION is installed; it listens on $LISTEN:$PORT."
if [ -z "$PUBLIC_HOST" ]; then
  say "Reach it from your computer with an SSH tunnel:  ssh -N -L $PORT:127.0.0.1:$PORT <you>@<this server>"
  say "then open http://localhost:$PORT. (With a domain, put an HTTPS reverse proxy in front: see docs/deploy.md.)"
  say "To let nodes (remote machines) connect from the internet, point a domain's DNS here, then run once:"
  say "  curl -fsSL -o expose-nodes.sh https://raw.githubusercontent.com/$REPO/main/scripts/expose-nodes.sh && sudo sh expose-nodes.sh <domain>"
  say "(it installs Caddy and makes only /xhaos/node public; see docs/nodes.md)."
fi
for p in $SAVED_OFF; do
  say "Left out by its saved setting (no): $p. To add it, re-run this installer with --with $p"
done
say "Settings: $CONF. Re-run this installer to update, or to add parts (--with devtools,dictation…)."
