#!/bin/sh
# shellcheck disable=SC2034,SC2154 # each scenario's d_NAME is read through eval
# Tests install.sh without touching this machine's system.
#
#   sh scripts/test-install.sh               every scenario, here, as a user
#                                            (not root): a temporary folder
#                                            stands for / (XHAOS_TEST_ROOT), and
#                                            stubs stand for sudo, systemctl,
#                                            useradd, install's -o/-g and git
#   sh scripts/test-install.sh --container [IMAGE]
#                                            the same scenarios as root in a
#                                            throwaway container (podman, else
#                                            docker; IMAGE debian:12 by default),
#                                            with its real /etc, useradd and
#                                            install; only systemctl is a stub
#
# Environment: ONLY="fresh today ..." runs only those scenarios; VERBOSE=1
# prints every installer run; XHAOS_TEST_OLD_INSTALL=FILE also checks an
# update from that older install.sh (here only); XHAOS_TEST_SH=bash runs
# install.sh with that shell (default sh); XHAOS_TEST_ENGINE=docker.
#
# Releases come from a folder (file:// URLs, checksums as published), so
# nothing is downloaded. Optional parts are never installed: they are either
# off, or marked installed in install.conf (dictation and the classifier, so
# their flags and service files are there as on a real server).
set -eu

REPO=$(cd "$(dirname "$0")/.." && pwd)
INSTALL=$REPO/install.sh
MODE=local IMAGE=debian:12
XSH=$(command -v "${XHAOS_TEST_SH:-sh}") || { echo "no shell ${XHAOS_TEST_SH:-sh}" >&2; exit 2; }
case ${1:-} in
  --container) MODE=container; IMAGE=${2:-debian:12} ;;
  --inside) MODE=inside ;;
  "") ;;
  *) echo "usage: sh scripts/test-install.sh [--container [IMAGE]]" >&2; exit 2 ;;
esac

if [ "$MODE" = container ]; then
  engine=${XHAOS_TEST_ENGINE:-}
  if [ -z "$engine" ]; then
    if command -v podman >/dev/null 2>&1; then engine=podman; else engine=docker; fi
  fi
  echo "Running the scenarios in $IMAGE with $engine (as root in the container)."
  # shellcheck disable=SC2016 # expanded in the container
  exec "$engine" run --rm -v "$REPO:/src:ro" -e XHAOS_TEST_INSIDE=1 -e ONLY="${ONLY:-}" -e VERBOSE="${VERBOSE:-}" -e XHAOS_TEST_SH="${XHAOS_TEST_SH:-}" "$IMAGE" \
    sh -c 'export DEBIAN_FRONTEND=noninteractive; apt-get update -qq >/dev/null && apt-get install -y -qq curl ca-certificates >/dev/null && sh /src/scripts/test-install.sh --inside'
fi

if [ "$MODE" = inside ]; then
  # Root, with the real /etc: only in a container made for this.
  if [ "${XHAOS_TEST_INSIDE:-}" != 1 ] || { [ ! -f /run/.containerenv ] && [ ! -f /.dockerenv ]; }; then
    echo "--inside runs only in the container that --container starts" >&2; exit 2
  fi
  [ "$(id -u)" -eq 0 ] || { echo "--inside needs root in the container" >&2; exit 2; }
else
  [ "$(id -u)" -ne 0 ] || { echo "run it as a user, not root (or use --container)" >&2; exit 2; }
fi

W=$(mktemp -d "${TMPDIR:-/tmp}/xhaos-test-install.XXXXXX")
trap 'rm -rf "$W"' EXIT
case $(uname -m) in aarch64|arm64) ARCH=arm64 ;; *) ARCH=amd64 ;; esac
V1=v9.9.0 V2=v9.9.1

# ---- releases, stubs, tools -------------------------------------------------

for v in $V1 $V2; do
  n=xhaos-$v-linux-$ARCH
  mkdir -p "$W/rel/$v/$n"
  # shellcheck disable=SC2016 # the stub's own code
  printf '#!/bin/sh\n[ "${1:-}" = -version ] && echo %s\nexit 0\n' "$v" >"$W/rel/$v/$n/xhaos"
  chmod 755 "$W/rel/$v/$n/xhaos"
  tar -czf "$W/rel/$v/$n.tar.gz" -C "$W/rel/$v" "$n"
  (cd "$W/rel/$v" && sha256sum "$n.tar.gz" >SHA256SUMS)
done

mkdir -p "$W/stubs"
stub() { cat >"$W/stubs/$1"; chmod 755 "$W/stubs/$1"; }
# systemctl: logs each call; units are enabled/active by marker files.
stub systemctl <<'EOF'
#!/bin/sh
st=${XHAOS_STUB_STATE:?}
echo "systemctl $*" >>"$st/systemctl.log"
case ${1:-} in
  is-enabled) [ -f "$st/enabled-$2" ]; exit ;;
  is-active) [ -f "$st/active-$2" ]; exit ;;
  enable|disable)
    op=$1; now=no; shift
    for a in "$@"; do
      case $a in
        --now) now=yes ;;
        -*) ;;
        *) if [ "$op" = enable ]; then touch "$st/enabled-$a"; [ "$now" = no ] || touch "$st/active-$a"
           else rm -f "$st/enabled-$a"; [ "$now" = no ] || rm -f "$st/active-$a"; fi ;;
      esac
    done ;;
  show) echo 0 ;;
esac
exit 0
EOF
if [ "$MODE" = local ]; then
  real_install=$(command -v install)
  stub sudo <<'EOF'
#!/bin/sh
# Runs the command as this user: every path it writes is under XHAOS_TEST_ROOT.
[ "${1:-}" = -u ] && shift 2
exec "$@"
EOF
  stub install <<EOF
#!/bin/sh
# install without -o/-g (owners need root).
n=\$#; i=0
while [ "\$i" -lt "\$n" ]; do
  a=\$1; shift; i=\$((i + 1))
  case \$a in -o|-g) shift; i=\$((i + 1)) ;; *) set -- "\$@" "\$a" ;; esac
done
exec $real_install "\$@"
EOF
  stub useradd <<'EOF'
#!/bin/sh
echo "useradd $*" >>"${XHAOS_STUB_STATE:?}/useradd.log"
EOF
  stub git <<'EOF'
#!/bin/sh
f=${XHAOS_STUB_STATE:?}/git-identity
case "$1 $2 ${3:-}" in
  "config --global user.name") if [ $# -gt 3 ]; then printf '%s\n' "$4" >"$f.name"; else cat "$f.name" 2>/dev/null; fi ;;
  "config --global user.email") if [ $# -gt 3 ]; then printf '%s\n' "$4" >"$f.email"; else cat "$f.email" 2>/dev/null; fi ;;
esac
exit 0
EOF
  stub hostname <<'EOF'
#!/bin/sh
echo test-host
EOF
  # Only these tools: no apt-get, no real sudo, systemctl, podman or browsers.
  mkdir -p "$W/bin"
  for t in sh awk sed grep tr cut cat cmp diff sha256sum tar gzip curl mktemp rm mkdir cp mv date id uname \
    head tail find du touch chmod ln env sleep getent wc setsid script timeout tee sort dirname ls printf test; do
    # The program, not a shell builtin (sudo runs "test" and "printf" too).
    p=""
    for dir in $(printf '%s' "$PATH" | tr ':' ' '); do
      if [ -x "$dir/$t" ] && [ ! -d "$dir/$t" ]; then p=$dir/$t; break; fi
    done
    [ -n "$p" ] || { echo "needs $t" >&2; exit 2; }
    ln -s "$p" "$W/bin/$t"
  done
  TPATH=$W/stubs:$W/bin
else
  TPATH=$W/stubs:$PATH
fi

# ---- scenario helpers --------------------------------------------------------

# new_root NAME: an empty system for a scenario: R stands for /, ST holds the
# stubs' state, D the scenario's logs.
new_root() {
  D=$W/$1; mkdir -p "$D/tmp" "$D/home" "$D/state"; ST=$D/state
  if [ "$MODE" = local ]; then
    R=$D/root
    mkdir -p "$R/run/systemd/system" "$R/etc/systemd/system" "$R/usr/local/bin" "$R/srv"
  else
    R=""
    rm -rf /etc/xhaos /etc/systemd/system/xhaos* /var/lib/xhaos /usr/local/bin/xhaos /srv/projects "/srv/my projects"
    mkdir -p /run/systemd/system /etc/systemd/system /usr/local/bin /srv
  fi
  U=$R/etc/systemd/system/xhaos.service C=$R/etc/xhaos/install.conf S=$R/etc/xhaos/xhaos.service.sha256
  BIN=$R/usr/local/bin/xhaos
  RUN=0
}
ienv() {
  env PATH="$TPATH" HOME="$D/home" TMPDIR="$D/tmp" SHELL=/bin/sh XHAOS_STUB_STATE="$ST" XHAOS_TEST_ROOT="$R" \
    XHAOS_BASE_URL="file://$W/rel" "$@"
}
# batch LOG VERSION ARGS...: install.sh without a terminal. RC is its exit code.
batch() {
  LOG=$D/$1.log v=$2; shift 2; RUN=$((RUN + 1))
  set +e; ienv XHAOS_VERSION="$v" setsid -w "$XSH" "$INSTALL" "$@" </dev/null >"$LOG" 2>&1; RC=$?; set -e
  shown
}
# term LOG ANSWERS VERSION ARGS...: install.sh at a terminal (script's pty),
# answering ANSWERS (printf %b; unanswered questions get their default).
term() {
  LOG=$D/$1.log a=$2 v=$3; shift 3; RUN=$((RUN + 1))
  set +e
  printf '%b' "$a" | ienv XHAOS_VERSION="$v" timeout 120 script -qec "'$XSH' '$INSTALL' $*" /dev/null >"$LOG.raw" 2>&1
  RC=$?; set -e
  tr -d '\r' <"$LOG.raw" >"$LOG"
  shown
}
shown() {
  if [ -n "${VERBOSE:-}" ]; then printf '%s %s (exit %s)\n' '---' "$LOG" "$RC"; sed 's/^/  | /' "$LOG"; fi
}
fail() {
  printf 'FAIL: %s\n' "$*"
  if [ -n "${LOG:-}" ] && [ -f "$LOG" ]; then printf 'last run (%s, exit %s):\n' "$LOG" "${RC:-?}"; sed 's/^/  | /' "$LOG"; fi
  exit 1
}
ok_run() { [ "$RC" -eq 0 ] || fail "install.sh exited $RC"; }
contains() { grep -qF -e "$2" "$1" || fail "$1 lacks: $2"; }
lacks() { if grep -qF -e "$2" "$1"; then fail "$1 has: $2"; fi; }
same() { cmp -s "$1" "$2" || { diff -u "$1" "$2" || true; fail "$1 and $2 differ"; }; }
# conf_is NAME VALUE: install.conf (sourced) sets NAME to VALUE.
conf_is() {
  # shellcheck source=/dev/null
  got=$( . "$C"; eval "printf '%s' \"\${$1}\"")
  [ "$got" = "$2" ] || fail "install.conf: $1='$got', want '$2'"
}
# section_of FILE LINE: the [Section] LINE is in.
section_of() { awk -v l="$2" '/^\[.*\]$/ { s = $0 } $0 == l { print s; exit }' "$1"; }
no_backups() { if ls "$U".bak* >/dev/null 2>&1; then fail "unexpected backup: $(ls "$U".bak*)"; fi; }
sum_ok() { [ "$(cat "$S")" = "$(sha256sum <"$U" | cut -c1-64)" ] || fail "$S is not the sum of $U"; }
# No question but these (the ones a run may ask) at the terminal.
QUESTIONS="Where will your projects live|A domain name a reverse proxy|Git name|Git email|Install it?|Replace it with the managed one?|Restart Xhaos now?|Start Xhaos now"
asked_only() {
  printf '%s\n' "$QUESTIONS" | tr '|' '\n' | while IFS= read -r qn; do
    case "|$1|" in *"|$qn|"*) continue ;; esac
    if grep -qF -e "$qn" "$LOG"; then echo "asked: $qn"; fi
  done >"$D/asked"
  [ ! -s "$D/asked" ] || fail "unexpected question: $(cat "$D/asked")"
  [ -z "$1" ] || printf '%s\n' "$1" | tr '|' '\n' | while IFS= read -r qn; do
    grep -qF -e "$qn" "$LOG" || { echo "not asked: $qn"; exit 1; }
  done || fail "an expected question was not asked: $1"
}

# A server like the one in production: dictation and the classifier on.
server_conf() {
  mkdir -p "$R/etc/xhaos"
  cat >"$C" <<EOF
# Xhaos installer settings: edit, then re-run install.sh to apply.
PROJECTS='$R/srv/projects'
PUBLIC_HOST='${1:-}'
TRUSTED_PROXY=''
LISTEN='127.0.0.1'
PORT='5180'
DEVTOOLS='no'
FLUTTER='no'
BROWSERS='no'
PODMAN='no'
DICTATION='yes'
CLASSIFIER='yes'
DICTATION_SERVICE='yes'
# The public HTTPS address nodes connect to (docs/nodes.md); empty: https:// and PUBLIC_HOST.
NODE_URL=''
EOF
}
# seed [PUBLIC_HOST]: that server, installed (V1) by this installer.
seed() {
  server_conf "${1:-}"
  printf 'Xhaos agents\n' >"$ST/git-identity.name"; printf 'agents@test-host\n' >"$ST/git-identity.email"
  batch seed "$V1"; ok_run
  grep -qF "Managed by the Xhaos installer" "$U" || fail "seed: no managed unit"
}
# as_old_installer: what an installer from before this change left: no sum
# of the service file, no EXTRA_ settings.
as_old_installer() {
  rm -f "$S"
  grep -v '^EXTRA_\|^# More flags for Xhaos\|^# line as "\[Section\]' "$C" >"$D/conf" && cat "$D/conf" >"$C"
}
# edit_exec TEXT: appends TEXT to the service file's ExecStart, by hand.
edit_exec() { sed "s|^ExecStart=.*|&$1|" "$U" >"$D/unit" && cat "$D/unit" >"$U"; }
set_conf() { sed "s|^$1=.*|$1='$2'|" "$C" >"$D/conf" && cat "$D/conf" >"$C"; }

# ---- scenarios ---------------------------------------------------------------

d_fresh="fresh install, no terminal (every default)"
t_fresh() {
  new_root fresh
  batch run "$V1" --without devtools,flutter,browsers,podman,dictation,classifier; ok_run
  [ "$("$BIN" -version)" = "$V1" ] || fail "binary not installed"
  contains "$U" "Managed by the Xhaos installer"
  contains "$U" "ExecStart=$R/usr/local/bin/xhaos -db $R/var/lib/xhaos/data/xhaos.db -sandbox on"
  contains "$U" "ReadWritePaths=$R/var/lib/xhaos $R/srv/projects"
  [ -d "$R/srv/projects" ] || fail "projects folder not made"
  conf_is PROJECTS "$R/srv/projects"; conf_is PUBLIC_HOST ""; conf_is EXTRA_ARGS ""; conf_is EXTRA_UNIT_LINES ""
  conf_is CLASSIFIER no; conf_is DICTATION no
  sum_ok; no_backups
  lacks "$LOG" "Changes to"
  contains "$ST/systemctl.log" "systemctl enable --now xhaos"
}

d_update="update, complete install.conf from an older installer: no questions, service file unchanged"
t_update() {
  new_root update; seed; as_old_installer
  cp "$U" "$D/unit.before"
  term run 'y\n' "$V2"; ok_run
  contains "$LOG" "Updating Xhaos $V1 → $V2."
  asked_only "Restart Xhaos now?"
  same "$U" "$D/unit.before"; no_backups; sum_ok
  lacks "$LOG" "Changes to"; lacks "$LOG" "Kept"; lacks "$LOG" "Warning"
  contains "$ST/systemctl.log" "systemctl restart xhaos"
  conf_is PROJECTS "$R/srv/projects"; conf_is DICTATION yes; conf_is CLASSIFIER yes
}

d_today="2026-12-21: -public-host/-trusted-proxy added by hand to a managed unit, install.conf empty: kept, saved, diff shown"
t_today() {
  new_root today; seed; as_old_installer
  set_conf PROJECTS ""
  edit_exec " -public-host xhaos.example.com -trusted-proxy 127.0.0.1,::1"
  cp "$U" "$D/unit.hand"
  term run 'y\n' "$V2"; ok_run
  asked_only "Restart Xhaos now?"
  contains "$LOG" "Kept -public-host xhaos.example.com from $U; saved to $C (PUBLIC_HOST)."
  contains "$LOG" "Kept -trusted-proxy 127.0.0.1,::1 from $U; saved to $C (TRUSTED_PROXY)."
  contains "$LOG" "Projects folders: $R/srv/projects (from $U; saved to $C)."
  conf_is PUBLIC_HOST xhaos.example.com; conf_is TRUSTED_PROXY "127.0.0.1,::1"; conf_is PROJECTS "$R/srv/projects"
  conf_is EXTRA_ARGS ""
  contains "$U" " -sandbox on -public-host xhaos.example.com -trusted-proxy 127.0.0.1,::1 -dictation-cmd "
  [ "$(grep -c -- '-public-host' "$U")" -eq 1 ] || fail "-public-host twice"
  contains "$LOG" "Changes to $U:"
  contains "$LOG" "  -ExecStart="; contains "$LOG" "  +ExecStart="
  set -- "$U".bak-*; { [ -f "$1" ] && [ $# -eq 1 ]; } || fail "want one $U.bak-YYYYMMDD-HHMMSS"
  same "$1" "$D/unit.hand"
  case $1 in *.bak-[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]-[0-9][0-9][0-9][0-9][0-9][0-9]) ;; *) fail "backup name: $1" ;; esac
  lacks "$LOG" "Warning"; sum_ok
  # Again: nothing changes, nothing asked.
  cp "$U" "$D/unit.after"; cp "$C" "$D/conf.after"
  term again '' "$V2"; ok_run
  asked_only ""; lacks "$LOG" "Changes to"; lacks "$LOG" "Kept"
  same "$U" "$D/unit.after"; same "$C" "$D/conf.after"
}

d_today_batch="the same hand edit on a unit this installer wrote, unattended (--no-restart, as expose-nodes.sh runs it)"
t_today_batch() {
  new_root today_batch; seed
  edit_exec " -trusted-proxy 127.0.0.1,::1 -public-host xhaos.example.com"
  batch run "$V2" --no-restart; ok_run
  contains "$LOG" "Kept -public-host xhaos.example.com from $U"
  conf_is PUBLIC_HOST xhaos.example.com; conf_is TRUSTED_PROXY "127.0.0.1,::1"
  contains "$U" " -public-host xhaos.example.com -trusted-proxy 127.0.0.1,::1 "
  contains "$LOG" "Changes to $U:"; contains "$LOG" "Restart Xhaos when convenient"
  set -- "$U".bak-*; [ -f "$1" ] || fail "no backup"
  lacks "$ST/systemctl.log" "systemctl restart xhaos"
}

d_today_yes="the same hand edit, updated with --yes at a terminal: kept, restarted, nothing asked"
t_today_yes() {
  new_root today_yes; seed
  edit_exec " -public-host xhaos.example.com -trusted-proxy 127.0.0.1,::1"
  term run '' "$V2" --yes; ok_run
  asked_only ""
  contains "$LOG" "Kept -public-host xhaos.example.com from $U"
  conf_is PUBLIC_HOST xhaos.example.com; conf_is TRUSTED_PROXY "127.0.0.1,::1"
  contains "$U" " -public-host xhaos.example.com -trusted-proxy 127.0.0.1,::1 "
  contains "$ST/systemctl.log" "systemctl restart xhaos"
  set -- "$U".bak-*; [ -f "$1" ] || fail "no backup"
}

d_unknown="unknown flags and lines in a managed unit: kept in order, warned about, saved (EXTRA_ARGS, EXTRA_UNIT_LINES)"
t_unknown() {
  new_root unknown; seed; as_old_installer
  edit_exec ' -verbose -root "/srv/my projects" -artifact-max-file 1048576'
  awk '{ sub(/^Environment=WAILS_SERVER_PORT=5180$/, "Environment=WAILS_SERVER_PORT=5181"); print }
    /^Description=Xhaos agent workspace$/ { print "After=caddy.service" }
    /^Restart=on-failure$/ { print "LimitNOFILE=65536"; print "Environment=\"GREETING=it\047s here\"" }
    END { printf "\n[X-Ops]\nOwner=ops team\n" }' "$U" >"$D/unit" && cat "$D/unit" >"$U"
  cp "$U" "$D/unit.hand"
  term run 'y\n' "$V2"; ok_run
  asked_only "Restart Xhaos now?"
  for w in '-verbose' '-root "/srv/my projects"' '-artifact-max-file 1048576'; do
    contains "$LOG" "Warning: kept $w in Xhaos's flags"
  done
  contains "$LOG" "Warning: kept the line After=caddy.service in [Unit]"
  contains "$LOG" "Warning: kept the line LimitNOFILE=65536 in [Service]"
  contains "$LOG" "Warning: kept the line Owner=ops team in [X-Ops]"
  contains "$LOG" "Kept WAILS_SERVER_PORT=5181 from $U; saved to $C (PORT)."
  contains "$U" ' -classifier-url unix:/run/xhaos-classifier/classifier.sock -verbose -root "/srv/my projects" -artifact-max-file 1048576'
  conf_is EXTRA_ARGS '-verbose -root "/srv/my projects" -artifact-max-file 1048576'
  conf_is PORT 5181
  contains "$U" "Environment=WAILS_SERVER_PORT=5181"
  [ "$(section_of "$U" "After=caddy.service")" = "[Unit]" ] || fail "After=caddy.service not in [Unit]"
  [ "$(section_of "$U" "LimitNOFILE=65536")" = "[Service]" ] || fail "LimitNOFILE not in [Service]"
  [ "$(section_of "$U" "Environment=\"GREETING=it's here\"")" = "[Service]" ] || fail "GREETING not in [Service]"
  [ "$(section_of "$U" "Owner=ops team")" = "[X-Ops]" ] || fail "Owner not in [X-Ops]"
  want="[Unit] After=caddy.service
[Service] LimitNOFILE=65536
[Service] Environment=\"GREETING=it's here\"
[X-Ops] Owner=ops team"
  conf_is EXTRA_UNIT_LINES "$want"
  contains "$LOG" "Changes to $U:"; set -- "$U".bak-*; same "$1" "$D/unit.hand"
  # Again: the kept settings stay, without warnings or changes.
  cp "$U" "$D/unit.after"
  term again '' "$V2"; ok_run
  asked_only ""; lacks "$LOG" "Warning"; lacks "$LOG" "Changes to"; same "$U" "$D/unit.after"
  # Dropped from install.conf: gone from the service file, not taken back.
  set_conf EXTRA_ARGS ""
  term drop 'y\n' "$V2"; ok_run
  lacks "$U" "-verbose"; lacks "$LOG" "Warning: kept -verbose"; conf_is EXTRA_ARGS ""
  contains "$U" "LimitNOFILE=65536"
}

handmade_unit() {
  cat >"$U" <<EOF
[Unit]
Description=Xhaos agent workspace
After=network-online.target
Wants=network-online.target

[Service]
User=xhaos
Group=xhaos
WorkingDirectory=$R/var/lib/xhaos
# Listen on localhost only; the reverse proxy is the way in.
Environment=WAILS_SERVER_HOST=127.0.0.1
Environment=WAILS_SERVER_PORT=5180
ExecStart=$R/usr/local/bin/xhaos -db $R/var/lib/xhaos/data/xhaos.db -sandbox on \\
  -public-host xhaos.example.com -trusted-proxy 127.0.0.1,::1
Restart=on-failure
# Hardening that leaves the sandbox working.
ProtectSystem=strict
ReadWritePaths=$R/var/lib/xhaos $R/srv/projects
PrivateTmp=yes
ProtectKernelTunables=yes
ProtectControlGroups=yes
RestrictSUIDSGID=yes

[Install]
WantedBy=multi-user.target
EOF
}
# A server set up by hand, as in docs/deploy.md: the binary, its service, no
# install.conf.
handmade_server() {
  mkdir -p "$R/srv/projects"
  cp "$W/rel/$V1/xhaos-$V1-linux-$ARCH/xhaos" "$BIN"
  handmade_unit; cp "$U" "$D/unit.hand"
  touch "$ST/enabled-xhaos" "$ST/active-xhaos"
  printf 'Xhaos agents\n' >"$ST/git-identity.name"; printf 'agents@test-host\n' >"$ST/git-identity.email"
}
NOPARTS=--without=devtools,flutter,browsers,podman,dictation,classifier

d_handmade="a hand-made unit (no MARK): diff, \"Replace it?\" yes, kept as .bak, its settings adopted"
t_handmade() {
  new_root handmade; handmade_server
  term run 'y\ny\n' "$V1" "$NOPARTS"; ok_run
  asked_only "Replace it with the managed one?|Restart Xhaos now?"
  contains "$LOG" "was written by hand"; contains "$LOG" "Changes to $U:"
  same "$U.bak" "$D/unit.hand"
  contains "$LOG" "The old one is kept as $U.bak."
  contains "$U" "Managed by the Xhaos installer"
  contains "$U" " -sandbox on -public-host xhaos.example.com -trusted-proxy 127.0.0.1,::1"
  conf_is PUBLIC_HOST xhaos.example.com; conf_is TRUSTED_PROXY "127.0.0.1,::1"; conf_is PROJECTS "$R/srv/projects"
  lacks "$LOG" "Warning"; sum_ok
  # The next run sees the unit it wrote.
  term again '' "$V1" "$NOPARTS"; ok_run
  asked_only ""; lacks "$LOG" "Changes to"
}

d_handmade_no="a hand-made unit, \"Replace it?\" no: left as it is, no backup, no sum"
t_handmade_no() {
  new_root handmade_no; handmade_server
  term run 'n\n' "$V1" "$NOPARTS"; ok_run
  asked_only "Replace it with the managed one?"
  contains "$LOG" "Kept; the service file is not updated."
  same "$U" "$D/unit.hand"; no_backups
  [ ! -e "$S" ] || fail "sum written for a unit it did not write"
}

d_handmade_bak="a hand-made unit with an older .bak beside it: that .bak stays, the new backup is timestamped"
t_handmade_bak() {
  new_root handmade_bak; handmade_server
  echo "an older backup" >"$U.bak"
  term run 'y\n' "$V1" "$NOPARTS"; ok_run
  [ "$(cat "$U.bak")" = "an older backup" ] || fail "$U.bak overwritten"
  set -- "$U".bak-*; [ -f "$1" ] || fail "no timestamped backup"
  same "$1" "$D/unit.hand"
}

d_old_conf="install.conf without PROJECTS: taken from the unit, not asked"
t_old_conf() {
  new_root old_conf; seed; as_old_installer
  grep -v '^PROJECTS=' "$C" >"$D/conf" && cat "$D/conf" >"$C"
  cp "$U" "$D/unit.before"
  term run 'y\n' "$V2"; ok_run
  asked_only "Restart Xhaos now?"
  contains "$LOG" "Projects folders: $R/srv/projects (from $U; saved to $C)."
  conf_is PROJECTS "$R/srv/projects"
  same "$U" "$D/unit.before"
}

d_twice="an update, then the same run again: the second changes nothing and asks nothing"
t_twice() {
  new_root twice; seed
  term first 'y\n' "$V2"; ok_run
  asked_only "Restart Xhaos now?"
  cp "$U" "$D/unit.1"; cp "$C" "$D/conf.1"; cp "$ST/systemctl.log" "$D/sys.1"
  term second '' "$V2"; ok_run
  asked_only ""
  contains "$LOG" "Xhaos $V2 is already installed."
  lacks "$LOG" "Changes to"; lacks "$LOG" "Warning"
  same "$U" "$D/unit.1"; same "$C" "$D/conf.1"; no_backups
  if tail -n +"$(($(wc -l <"$D/sys.1") + 1))" "$ST/systemctl.log" | grep -Eq '^systemctl (restart|daemon-reload|enable|disable)( |$)'; then
    fail "the second run restarted or reloaded: $(tail -n 5 "$ST/systemctl.log")"
  fi
}

d_conf_wins="a hand-set -public-host that install.conf sets otherwise: install.conf's wins, with a warning"
t_conf_wins() {
  new_root conf_wins; seed new.example.com
  sed 's| -public-host new.example.com||' "$U" >"$D/unit" && cat "$D/unit" >"$U"
  edit_exec " -public-host old.example.com"
  batch run "$V1"; ok_run
  contains "$LOG" "Warning: $U has -public-host old.example.com, but $C has PUBLIC_HOST='new.example.com'"
  contains "$U" "-public-host new.example.com"; lacks "$U" "old.example.com"
  conf_is PUBLIC_HOST new.example.com
}

d_conf_removes="PUBLIC_HOST emptied in install.conf (unit as the installer wrote it): the flags go, not taken back"
t_conf_removes() {
  new_root conf_removes; seed xhaos.example.com
  contains "$U" "-public-host xhaos.example.com -trusted-proxy 127.0.0.1,::1"
  set_conf PUBLIC_HOST ""; set_conf TRUSTED_PROXY ""
  batch run "$V1" --no-restart; ok_run
  lacks "$U" "-public-host"; lacks "$U" "-trusted-proxy"; lacks "$LOG" "Kept"
  conf_is PUBLIC_HOST ""
  contains "$LOG" "Changes to $U:"
}

d_old_installer="update from an older install.sh (XHAOS_TEST_OLD_INSTALL): nothing kept as a hand edit; unchanged unless that installer wrote it otherwise"
t_old_installer() {
  new_root old_installer
  sed -e "s#^BIN=/#BIN=$R/#" -e "s#^HOME_DIR=/#HOME_DIR=$R/#" -e "s#^CONF_DIR=/#CONF_DIR=$R/#" -e "s#^UNIT=/#UNIT=$R/#" \
    -e "s#^CLS_UNIT=/#CLS_UNIT=$R/#" -e "s#^DICT_UNIT=/#DICT_UNIT=$R/#" -e "s#\[ -d /run/systemd/system \]#[ -d $R/run/systemd/system ]#" \
    "$XHAOS_TEST_OLD_INSTALL" >"$D/old-install.sh"
  [ "$(grep -c "$R/" "$D/old-install.sh")" -ge 5 ] || fail "could not point the old installer at the test root"
  server_conf
  printf 'Xhaos agents\n' >"$ST/git-identity.name"; printf 'agents@test-host\n' >"$ST/git-identity.email"
  RUN=$((RUN + 1)); LOG=$D/old.log
  set +e; ienv XHAOS_VERSION="$V1" setsid -w "$XSH" "$D/old-install.sh" </dev/null >"$LOG" 2>&1; RC=$?; set -e; shown; ok_run
  cp "$U" "$D/unit.old"
  # Parts that installer did not know yet are offered at a terminal (never
  # decided); left out here, so nothing is downloaded.
  new_parts=""
  for p in DEVTOOLS FLUTTER BROWSERS PODMAN DICTATION CLASSIFIER; do
    grep -q "^$p=" "$C" || new_parts="$new_parts,$(printf '%s' "$p" | tr '[:upper:]' '[:lower:]')"
  done
  args=""
  if [ -n "$new_parts" ]; then echo "parts that installer did not know, left out: ${new_parts#,}"; args="--without=${new_parts#,}"; fi
  # shellcheck disable=SC2086 # empty, or one option
  term run 'y\n' "$V2" $args; ok_run
  asked_only "Restart Xhaos now?"
  lacks "$LOG" "Warning"; lacks "$LOG" "Kept"
  conf_is EXTRA_ARGS ""; conf_is EXTRA_UNIT_LINES ""; sum_ok
  # What older installers wrote otherwise (loopback ports before the sockets)
  # is the installer's own: replaced, shown, backed up.
  if cmp -s "$U" "$D/unit.old"; then no_backups; lacks "$LOG" "Changes to $U:"
  else
    contains "$LOG" "Changes to $U:"; set -- "$U".bak-*; same "$1" "$D/unit.old"
    echo "the service file changed (the old installer wrote it otherwise):"; diff "$D/unit.old" "$U" | grep '^[<>]' | cut -c1-160 || true
  fi
  cp "$U" "$D/unit.new"
  # shellcheck disable=SC2086 # empty, or one option
  term again '' "$V2" $args; ok_run
  asked_only ""; same "$U" "$D/unit.new"
}

# ---- run ------------------------------------------------------------------------

ALL="fresh update today today_batch today_yes unknown handmade handmade_no handmade_bak old_conf twice conf_wins conf_removes"
if [ -n "${XHAOS_TEST_OLD_INSTALL:-}" ] && [ "$MODE" = local ]; then ALL="$ALL old_installer"; fi
pass=0 failed=""
echo "install.sh scenarios ($MODE, install.sh run by $(readlink -f "$XSH"))"
for t in ${ONLY:-$ALL}; do
  set +e
  (set -e; "t_$t") >"$W/$t.out" 2>&1
  rc=$?
  set -e
  eval "d=\$d_$t"
  if [ "$rc" -eq 0 ]; then
    pass=$((pass + 1)); printf 'ok    %s: %s\n' "$t" "$d"
    [ -z "${VERBOSE:-}" ] || sed 's/^/      /' "$W/$t.out"
  else
    failed="$failed $t"; printf 'FAIL  %s: %s\n' "$t" "$d"; sed 's/^/      /' "$W/$t.out"
  fi
done
if [ -n "$failed" ]; then echo "failed:$failed ($pass passed)"; exit 1; fi
echo "all $pass passed"
