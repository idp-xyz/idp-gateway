#!/usr/bin/env bash
# Replace the package of ONE gateway pool on the host: the programs that changed, and compose.yml (the gateway's descriptor limit).
#
#   swap-pool.sh <site.env> <new bundle directory> [--check-only | --no-layout-check]
#
# --check-only does every check and says what the swap would change, and changes nothing in the pool (its log is a file in /var/tmp).
# SWAP_CALLER_CHECK (environment, optional): a shell command that exits 0 when a real call with a token goes through this pool. It is
# run (as whoever runs this script, 60 s at most) once the new gateway answers; if it fails the gateway is restarted once and it is run
# again. That restart clears a gateway that holds "no such name" for a service it asked for while that service was away (SH-15).
#
# The way back is the same command with the old bundle. One pool per call; root (or the pool's own account).
# What it recreates or restarts: the agentgateway container (once; restarted once more if the caller check fails), gateway-authz (egress,
# only when the program it runs differs), the keeper and gateway-fabric (host processes). Nothing else, no publication, no `config`, no `start`.
# Exit: 0 done and verified; 2 usage; 3 refused, nothing touched; 4 did not work, the old package is back and serving;
#       5 did not work AND putting the old package back did not work either, or calls do not go through on it (act now);
#       6 swapped and serving, but a check failed (the caller check too).
set -Eeuo pipefail
# sort, comm and join have to agree on the order whatever the language of the machine is; install.sh keeps the machine's own setting
sort() { LC_ALL=C command sort "$@"; }
comm() { LC_ALL=C command comm "$@"; }
join() { LC_ALL=C command join "$@"; }

GATEWAY_BOUND=30          # seconds the recreated gateway has to answer its read-back port with the same configuration
UP_TIMEOUT=150            # seconds for `docker compose stop` / `up` / `restart` itself, above the container's own stop limit of 60 s

usage() { echo "usage: swap-pool.sh <site.env> <new bundle> [--check-only | --no-layout-check]" >&2; exit 2; }
[ $# -ge 2 ] && [ $# -le 3 ] || usage
LAYOUT_CHECK=1; CHECK_ONLY=
if [ $# = 3 ]; then case "$3" in --check-only) CHECK_ONLY=1;; --no-layout-check) LAYOUT_CHECK=;; *) usage;; esac; fi
SITE="$(readlink -f "$1")"; NEW="$(readlink -f "$2")"
[ -s "$SITE" ] || { echo "no site.env at $1" >&2; exit 2; }
[ -d "$NEW" ] || { echo "no bundle at $2" >&2; exit 2; }
KIND= ; FABRIC_LISTEN= ; FABRIC_OPS_PORT= ; FABRIC_SERVER_NAME= ; FABRIC_AUTHZ_PORT= ; OPS_CA_FILE=
# shellcheck disable=SC1090
. "$SITE"
KIND="${KIND:-egress}"
C="$ROOT/deploy/compose"
F="$ROOT/fabric"
KEEPER="$POOL_NAME-keep.service"
FAB="$POOL_NAME-fabric.service"
[ -d "$C" ] && [ -d "$ROOT/bin" ] || { echo "$ROOT is not an installed pool" >&2; exit 2; }
[ "$(id -u)" = 0 ] || [ "$(id -un)" = "$RUN_USER" ] || { echo "run as root (or as $RUN_USER)" >&2; exit 2; }

TS="$(date -u +%Y%m%dT%H%M%SZ)"
if [ -n "$CHECK_ONLY" ]; then LOG="$(mktemp "/var/tmp/swap-pool-check-$POOL_NAME-$TS.XXXXXX")"; else LOG="$ROOT/swap-$TS.log"; fi
T0="$(date +%s.%N)"
say() {   # a line on the terminal and in the log, with the time and the seconds since the start
  local line; line="$(date +%H:%M:%S.%3N) +$(awk -v a="$T0" -v b="$(date +%s.%N)" 'BEGIN{printf "%6.2f", b-a}')s  $*"
  echo "$line" >> "$LOG" 2>/dev/null || true
  echo "$line" 2>/dev/null || true
}
refuse() { say "REFUSED, nothing was touched: $*"; exit 3; }
TMP=               # a copy of the pool directory, while the layout check needs it
TMPC=              # copies of the new compose files (no secrets), readable by the pool's account for the dry run
DRYHOME=           # docker's settings directory for the dry runs, see dry()
ERRLINE=
cleanup_tmp() { [ -z "$TMP" ] || rm -rf "$TMP"; TMP=; [ -z "$TMPC" ] || rm -rf "$TMPC"; TMPC=; }
cleanup_dry() { [ -z "$DRYHOME" ] || rm -rf "$DRYHOME"; DRYHOME=; }
early_exit() {     # until the first change: a command that failed without a refusal must not end this without a word
  local rc=$?
  cleanup_tmp; cleanup_dry
  case $rc in 0|2|3) ;; *) say "STOPPED by an error (exit $rc, near line ${ERRLINE:-?}); nothing in the pool was changed. Log: $LOG";; esac
}
trap 'ERRLINE=$LINENO' ERR
trap early_exit EXIT
CHANGING=          # set from the first thing that is changed until the pool is verified to serve again

exec 9< "$ROOT"      # the lock is on the pool directory itself: no file is made for it
flock -n 9 || { echo "another swap of this pool is running" >&2; exit 3; }

as_run() { if [ "$(id -un)" = "$RUN_USER" ]; then "$@"; else runuser -u "$RUN_USER" -- "$@"; fi; }

# The compose files of this pool are exactly those the keeper runs with (README: the unit is what install.sh generated).
UNIT_TEXT="$(systemctl cat "$KEEPER")" || refuse "cannot read the unit $KEEPER"
FILES=()
while read -r _ f; do FILES+=(-f "$f"); done < <(printf '%s\n' "$UNIT_TEXT" | grep -v '^ *#' | grep -o -- '--compose-file [^ \\]*')
[ ${#FILES[@]} -gt 0 ] || refuse "no --compose-file in $KEEPER"
dc() { ( cd "$C" && as_run docker compose -p "$POOL_NAME" "${FILES[@]}" "$@" ); }
dc_bounded() { ( cd "$C" && as_run timeout "$UP_TIMEOUT" docker compose -p "$POOL_NAME" "${FILES[@]}" "$@" ); }

cid() { docker ps -aq --no-trunc --filter "label=com.docker.compose.project=$POOL_NAME" --filter "label=com.docker.compose.service=$1" \
          --filter label=com.docker.compose.oneoff=False | head -n1; }
running() { [ "$(docker inspect -f '{{.State.Running}}' "$(cid "$1")" 2>/dev/null)" = true ]; }
containers() {   # service  id  started  running  exit-code  config-hash  addresses   (one line per container of the pool)
  docker ps -aq --no-trunc --filter "label=com.docker.compose.project=$POOL_NAME" --filter label=com.docker.compose.oneoff=False \
    | xargs -r docker inspect -f '{{index .Config.Labels "com.docker.compose.service"}} {{.Id}} {{.State.StartedAt}} {{.State.Running}} {{.State.ExitCode}} {{index .Config.Labels "com.docker.compose.config-hash"}} {{range .NetworkSettings.Networks}}{{.IPAddress}},{{end}}' | sort
}
addresses() { containers | awk '$4=="true"{print $1, $7}'; }
recreated() { sed -n 's/.*Container \([^ ]*\) *Recreate *$/\1/p' | sort -u | tr '\n' ' '; }     # from the text of an `up --dry-run`
# `up --dry-run` makes ~/.docker (a plain `up` does not), and on the host the pool's account may not write to its home: give it a place.
# Where this runs as the pool's account, or DOCKER_CONFIG is set, nothing is changed (compose itself may be installed there).
if [ -z "${DOCKER_CONFIG:-}" ] && [ "$(id -un)" != "$RUN_USER" ]; then DRYHOME="$(mktemp -d /var/tmp/swap-docker.XXXXXX)"; chown "$RUN_USER:" "$DRYHOME"; fi
dry() {   # compose's own dry run of a full `up`: what it would recreate. Arguments: how to call compose up to the command
  local o
  o="$( cd "$C" && as_run env ${DRYHOME:+DOCKER_CONFIG="$DRYHOME"} docker compose -p "$POOL_NAME" "$@" up -d --dry-run 2>&1 )" \
    || { printf '%s\n' "$o" >> "$LOG"; return 1; }
  recreated <<<"$o"
}
stale() { dry "${FILES[@]}"; }   # with the files in place: what the next full `up` (keeper, `start`) would recreate
gateway_image() { python3 -I -c 'import json,sys; print(json.load(sys.stdin)["services"]["agentgateway"]["image"])'; }
exe_in() { docker exec "$(cid "$1")" sha256sum /proc/1/exe 2>/dev/null | cut -d' ' -f1; }
sum() { sha256sum "$1" | cut -d' ' -f1; }
history_sum() { ( cd "$ROOT/pool/history" && find . -type f ! -name '*.lock' ! -name '.lock' -print0 | sort -z | xargs -0 -r sha256sum ) | sha256sum | cut -d' ' -f1; }

rb() {           # GET a path of the gateway's read-back port with the publisher certificate
  curl -s --noproxy '*' -m 3 --cert "$ROOT/pki/publisher.crt" --key "$ROOT/pki/publisher.key" --cacert "$ROOT/pki/ca.crt" \
    --resolve "egress-gateway.idp.test:$READBACK_PORT:127.0.0.1" "https://egress-gateway.idp.test:$READBACK_PORT$1"
}
dump_digest() {  # the running configuration as the gateway itself reports it (without its startup settings; two lists it orders at random, sorted)
  rb /config_dump | python3 -I -c '
import hashlib, json, sys
def canon(x, key=""):
    if isinstance(x, dict): return {k: canon(v, k) for k, v in x.items()}
    if isinstance(x, list):
        out = [canon(v) for v in x]
        return sorted(out, key=lambda v: json.dumps(v, sort_keys=True)) if key in ("keys", "remove") else out
    return x
d = json.load(sys.stdin); d.pop("config", None)
print(hashlib.sha256(json.dumps(canon(d), sort_keys=True).encode()).hexdigest())'
}
keeper_ok() {    # whole, in step with what was published, and the last look did not fail
  local m; m="$(curl -s --noproxy '*' -m 3 "http://$KEEPER_METRICS_LISTEN/metrics")" || return 1
  grep -qx 'idp_gateway_pool_condition{condition="whole"} 1' <<<"$m" && grep -qx 'idp_gateway_pool_reconcile_outcome{outcome="IN_SYNC"} 1' <<<"$m" \
    && grep -qx 'idp_gateway_keeper_last_look_failed 0' <<<"$m"
}
fabric_open() { python3 -I "$NEW/install/mkfabric.py" open "$F/state/state.json"; }
generation() { python3 -I -c 'import json,sys; print(json.load(open(sys.argv[1])).get("generation"))' "$F/state/state.json"; }
status_port() {  # what gateway-fabric's status port tells the console; empty when this pool has none or the console's certificate is not here
  [ -n "$FABRIC_OPS_PORT" ] && [ -n "$OPS_CA_FILE" ] || return 0
  local console; console="$(dirname "$(dirname "$OPS_CA_FILE")")/console"
  [ -r "$console/client.key" ] || return 0
  local i out
  for i in $(seq 1 50); do
    out="$(curl -s --noproxy '*' -m 3 --cert "$console/client.crt" --key "$console/client.key" --cacert "$ROOT/pki/ca.crt" \
      --resolve "$FABRIC_SERVER_NAME:$FABRIC_OPS_PORT:127.0.0.1" "https://$FABRIC_SERVER_NAME:$FABRIC_OPS_PORT/v1/ops/fabric-status")" && break
    sleep 0.1
  done
  printf '%s' "$out"
}

FABRIC=
[ ! -e "$F/state/state.json" ] || FABRIC=1
[ -z "$FABRIC_LISTEN" ] || [ -n "$FABRIC" ] || refuse "site.env has FABRIC_LISTEN but there is no $F/state/state.json: not the state this script knows"

# ------------------------------------------------------------------------------------------------- 1. refusals, nothing is touched
say "pool $POOL_NAME ($KIND${FABRIC:+, published by gateway-fabric}) at $ROOT; new package: $(cat "$NEW/SOURCE" 2>/dev/null || echo "$NEW")"
[ -s "$NEW/SHA256SUMS" ] && ( cd "$NEW" && grep -v ' \./ops/' SHA256SUMS | sha256sum -c --quiet - ) >> "$LOG" 2>&1 || refuse "the new bundle does not match its SHA256SUMS (see $LOG)"
systemctl is-active --quiet "$KEEPER" || refuse "$KEEPER is not running"
[ -z "$FABRIC" ] || systemctl is-active --quiet "$FAB" || refuse "$FAB is not running"
keeper_ok || refuse "the keeper does not say whole / IN_SYNC: curl http://$KEEPER_METRICS_LISTEN/metrics"
if [ -n "$FABRIC" ]; then n="$(fabric_open)"; [ "$n" = 0 ] || refuse "Fabric has $n publication(s) without an end"; fi
BEFORE="$(containers)"
# the one-shot services (egress rules, placing of secrets): those another service waits for to complete. They are meant to have exited 0.
ONESHOT="$(dc config --format json | python3 -I -c 'import json,sys
print(" ".join(sorted({n for s in json.load(sys.stdin)["services"].values() for n,d in (s.get("depends_on") or {}).items() if d.get("condition")=="service_completed_successfully"})))')"
bad="$(awk -v one=" $ONESHOT " '$4!="true" && !($5==0 && index(one," "$1" ")) {print $1}' <<<"$BEFORE")"
[ -z "$bad" ] || refuse "containers not running: $bad"
docker image inspect "$GATEWAY_IMAGE" >/dev/null 2>&1 || refuse "the gateway image $GATEWAY_IMAGE is not on this machine"
DUMP0="$(dump_digest)" || refuse "the gateway's read-back port does not give its configuration"
dc config -q || refuse "docker compose does not accept the files that are in place"
STALE0="$(stale)" || refuse "compose's dry run of 'up' fails (see $LOG)"
say "before: keeper whole/IN_SYNC, $(grep -c ' true ' <<<"$BEFORE") containers running${FABRIC:+, Fabric generation $(generation), no open publication}, configuration ${DUMP0:0:12}"
[ -z "$STALE0" ] || say "note: already before the swap, the next full 'up' would recreate: $STALE0"
# how long the gateway that runs now (the one to be stopped) waits for requests in flight once it takes no new ones, as it says itself:
# set by its container (GATEWAY_DRAIN in compose.yml); 5 s in a container made before that was there, so the swap to the first package
# with it still cuts what takes longer.
waits() { rb /config_dump | python3 -I -c 'import json,sys; print(json.load(sys.stdin)["config"]["terminationMaxDeadline"])'; }
DRAIN="$(waits)" || refuse "the running gateway does not say how long it waits for requests in flight"
say "requests in flight: once the running gateway stops taking new ones it waits $DRAIN, then cuts them"

# what layout of the new bundle would change, tried on a copy of the pool directory
ALLOWED='^(bin/(gateway-control|gateway-fabric|gateway-authz)|deploy/compose/compose\.yml)$'
files_of() {     # every file and directory of a pool directory: mode, owner, content. $2: a path to read as $ROOT (the copy's own path in .env)
  python3 -I -c '
import hashlib, os, stat, sys
top, was, now = sys.argv[1], sys.argv[2].encode(), sys.argv[3].encode()
for d, dirs, files in os.walk(top):
    for n in sorted(dirs + files):
        p = os.path.join(d, n); r = os.path.relpath(p, top); s = os.lstat(p)
        if r.startswith("swap-"): continue
        if stat.S_ISREG(s.st_mode): what = hashlib.sha256(open(p, "rb").read().replace(was, now)).hexdigest()
        elif stat.S_ISLNK(s.st_mode): what = os.readlink(p)
        else: what = "-"
        print("%s\t%o\t%d:%d\t%s" % (r, s.st_mode, s.st_uid, s.st_gid, what))
' "$1" "${2:-$1}" "$ROOT" | sort
}
compare() {      # two lists of files_of, and the uid of the pool's account: "owner<tab>path" where only the owner changes, to that account; else "changed<tab>path"
  awk -F'\t' -v uid="$3" 'NR==FNR {is[$1]=$2 FS $4; own[$1]=$3; next}
    {seen[$1]=1; split($3, o, ":"); if (!($1 in is) || is[$1] != $2 FS $4) print "changed\t" $1; else if (own[$1] != $3) print (o[1] == uid ? "owner" : "changed") "\t" $1}
    END {for (p in is) if (!(p in seen)) print "changed\t" p}' "$1" "$2" | sort
}
if [ -n "$LAYOUT_CHECK" ]; then
  TMP="$(mktemp -d /var/tmp/swap-pool.XXXXXX)"      # holds a copy of the pool's secrets: 0700, removed right after
  cp -a "$ROOT" "$TMP/root"
  sed "s|^ROOT=.*|ROOT=$TMP/root|" "$SITE" > "$TMP/site.env"
  files_of "$TMP/root" > "$TMP/a"
  bash "$NEW/install/install.sh" "$TMP/site.env" layout >> "$LOG" 2>&1 || refuse "layout of the new bundle fails on a copy of the pool (see $LOG)"
  files_of "$TMP/root" "$TMP/root" > "$TMP/b"
  # layout ends with giving the pool's files to its account; a file that `fabric` made as root since the last layout then only changes hands
  DIFFER="$(compare "$TMP/a" "$TMP/b" "$(id -u "$RUN_USER")")"
  CHANGES="$(sed -n 's/^changed\t//p' <<<"$DIFFER")"; HANDED="$(sed -n 's/^owner\t//p' <<<"$DIFFER")"
  [ -z "$HANDED" ] || say "note: same content, but layout gives these to $RUN_USER: $(echo $HANDED)"
  say "layout on a copy would change: $(echo ${CHANGES:-nothing})"
  unexpected="$(grep -Ev "$ALLOWED" <<<"$CHANGES" | grep . || true)"
  [ -z "$unexpected" ] || refuse "layout would change files that this swap does not expect (changed by hand, or not the package this pool runs?): $(echo $unexpected)"

  # which containers a full `up` would recreate with the NEW compose files: compose's own dry run, with the pool as project directory
  TMPC="$(mktemp -d /var/tmp/swap-compose.XXXXXX)"; chmod 0755 "$TMPC"
  NEWFILES=()
  for f in "${FILES[@]}"; do
    [ "$f" != -f ] || continue
    install -m 0644 "$TMP/root/deploy/compose/$f" "$TMPC/$f"; NEWFILES+=(-f "$TMPC/$f")
  done
  dcn() { ( cd "$C" && as_run docker compose -p "$POOL_NAME" --project-directory "$C" "${NEWFILES[@]}" "$@" ); }
  dcn config -q >> "$LOG" 2>&1 || refuse "docker compose does not accept the new files (see $LOG)"
  IMAGE="$(dcn config --format json | gateway_image)"
  docker image inspect "$IMAGE" >/dev/null 2>&1 || refuse "the image of the new gateway, $IMAGE, is not on this machine"
  NEWSTALE="$(dry --project-directory "$C" "${NEWFILES[@]}")" || refuse "compose's dry run of 'up' with the new files fails (see $LOG)"
  printf 'dry run with the new compose files, would recreate: %s\n' "${NEWSTALE:-nothing}" >> "$LOG"
  others="$(comm -23 <(tr ' ' '\n' <<<"$NEWSTALE" | grep . || true) <(tr ' ' '\n' <<<"$STALE0" | grep . || true) | grep -v -- '-agentgateway-1$' | tr '\n' ' ' || true)"
  [ -z "${others// /}" ] || refuse "with the new compose files a full 'up' would also recreate: $others"
  cleanup_tmp
else
  say "note: --no-layout-check: what layout changes was not looked at first"
fi

if [ -n "$CHECK_ONLY" ]; then
  restart=no
  [ "$KIND" != egress ] || [ "$(exe_in gateway-authz)" = "$(sum "$NEW/bin/gateway-authz")" ] || restart=yes
  say "the swap would replace: $(echo ${CHANGES:-no file})"
  say "the swap would stop and start again: $KEEPER${FABRIC:+ and $FAB}"
  say "containers it would touch: agentgateway recreated: $(grep -q -- '-agentgateway-1 ' <<<"$NEWSTALE" && echo yes || echo no); gateway-authz restarted: $restart; no other"
  say "CHECK ONLY: every check passed, nothing in the pool was changed. Log: $LOG"
  exit 0
fi

CONFIG0="$(sum "$ROOT/pool/config/config.yaml")"; HISTORY0="$(history_sum)"
GEN0=; STATUS0=
if [ -n "$FABRIC" ]; then GEN0="$(generation)"; STATUS0="$(status_port)"; fi
PID0="$(docker inspect -f '{{.State.Pid}}' "$(cid agentgateway)")"
say "gateway limit before: $(awk '/Max open files/{print $4"/"$5}' "/proc/$PID0/limits" 2>/dev/null || echo unreadable)"

# ------------------------------------------------------------------------------------------------- 2. a copy of what will change
BACKUP="$ROOT/swap-backup-$TS"
( umask 077; mkdir "$BACKUP" )
cp -a "$ROOT/bin" "$BACKUP/bin"
cp -a "$C" "$BACKUP/compose"
say "copy of bin/ and deploy/compose/ in $BACKUP"

# ------------------------------------------------------------------------------------------------- putting it back
gateway_back() {   # wait for the recreated gateway: running, read-back answers, same configuration. $1: seconds
  local end=$(( $(date +%s) + $1 ))
  while [ "$(date +%s)" -le "$end" ]; do
    if [ "$(docker inspect -f '{{.State.Status}}' "$(cid agentgateway)" 2>/dev/null)" = exited ]; then say "the gateway container exited"; return 1; fi
    [ "$(dump_digest 2>/dev/null)" = "$DUMP0" ] && return 0
    sleep 0.2
  done
  return 1
}
follow_addresses() {   # a service that came back at another address: forget the pinned one and restart the gateway so that it resolves again
  [ "$(addresses)" != "$(awk '$4=="true"{print $1, $7}' <<<"$BEFORE")" ] || return 0
  say "ADDRESS CHANGED ($(diff <(awk '$4=="true"{print $1, $7}' <<<"$BEFORE") <(addresses) | grep '^[<>]' | tr '\n' ' ')): egress forget, then restart the gateway (a second short gap)"
  dc run --rm --no-deps egress forget >> "$LOG" 2>&1 || return 1
  dc restart agentgateway >> "$LOG" 2>&1
}
start_host_processes() {
  [ -z "$FABRIC" ] || systemctl start "$FAB"
  systemctl start "$KEEPER"
}
wait_keeper() { local i; for i in $(seq 1 300); do keeper_ok && return 0; sleep 0.3; done; return 1; }

caller_check() {   # 0: a call with a token went through, or none is configured. Restarts the gateway once if the first try fails.
  if [ -z "${SWAP_CALLER_CHECK:-}" ]; then say "note: a call with a token was not tried (SWAP_CALLER_CHECK is not set)"; return 0; fi
  if timeout 60 bash -c "$SWAP_CALLER_CHECK" >> "$LOG" 2>&1 9<&-; then say "a call with a token goes through"; return 0; fi
  say "the call with a token did NOT go through: restarting the gateway once (another short gap)"
  dc_bounded restart agentgateway >> "$LOG" 2>&1
  gateway_back "$GATEWAY_BOUND" || return 2
  if timeout 60 bash -c "$SWAP_CALLER_CHECK" >> "$LOG" 2>&1 9<&-; then say "a call with a token goes through after the restart of the gateway"; return 0; fi
  say "the call with a token still does NOT go through (what the command printed is in $LOG)"
  return 1
}

put_back() {
  set +e
  trap '' INT TERM
  say "PUTTING THE OLD PACKAGE BACK from $BACKUP"
  local f
  for f in gateway-control gateway-fabric gateway-authz gateway-limiter provider-signer; do
    [ -e "$BACKUP/bin/$f" ] && ! cmp -s "$BACKUP/bin/$f" "$ROOT/bin/$f" && cp -a "$BACKUP/bin/$f" "$ROOT/bin/$f.back" && mv -f "$ROOT/bin/$f.back" "$ROOT/bin/$f"
  done
  cp -a "$BACKUP/compose/." "$C/"
  # a gateway that does not serve has no request worth waiting for: stop it quickly
  local quick=(); [ "$(dump_digest 2>/dev/null)" = "$DUMP0" ] || quick=(--timeout 5)
  if [ "$KIND" = egress ]; then   # before the gateway: when the gateway is away this falls into the same gap
    if ! running gateway-authz || [ "$(exe_in gateway-authz)" != "$(sum "$ROOT/bin/gateway-authz")" ]; then docker restart "$(cid gateway-authz)" >> "$LOG" 2>&1; fi
  fi
  dc up -d --no-deps --pull never ${quick[@]+"${quick[@]}"} agentgateway >> "$LOG" 2>&1
  follow_addresses
  if ! gateway_back "$GATEWAY_BOUND"; then
    say "still not back: recreating the gateway with the old files"
    dc up -d --no-deps --pull never --timeout 5 --force-recreate agentgateway >> "$LOG" 2>&1
    follow_addresses
    gateway_back "$GATEWAY_BOUND" || { say "THE OLD PACKAGE DOES NOT COME UP EITHER. The pool is not serving. Log: $LOG ; docker compose ps -a in $C"; start_host_processes; exit 5; }
  fi
  say "the gateway serves again, with the same configuration ${DUMP0:0:12}"
  local bad=; caller_check || bad=1
  start_host_processes
  wait_keeper || { say "the gateway serves, but the keeper does not say whole / IN_SYNC"; exit 5; }
  [ -z "$bad" ] || { say "THE OLD FILES ARE BACK, but the call with a token does not go through. Look at the pool now. Log: $LOG"; exit 5; }
  say "old package is back: keeper whole/IN_SYNC. The swap did NOT happen."
  exit 4
}
on_exit() {
  local rc=$?
  cleanup_tmp; cleanup_dry
  if [ -z "$CHANGING" ]; then case $rc in 0|3|6) ;; *) say "STOPPED by an error (exit $rc, near line ${ERRLINE:-?}) after the swap: it is in place, the rest was not checked. Log: $LOG";; esac; fi
  if [ -n "$CHANGING" ]; then CHANGING=; say "stopped in the middle (exit $rc, near line ${ERRLINE:-?})"; put_back; fi
}
trap on_exit EXIT
trap 'exit 130' INT TERM
trap '' HUP PIPE     # a dropped terminal does not stop it half way; the log has everything

# ------------------------------------------------------------------------------------------------- 3. keeper and fabric stop, layout
CHANGING=1
say "stop $KEEPER${FABRIC:+ and $FAB}"
systemctl stop "$KEEPER"
if [ -n "$FABRIC" ]; then
  systemctl stop "$FAB"
  n="$(fabric_open)"
  if [ "$n" != 0 ]; then CHANGING=; start_host_processes; refuse "a publication arrived while stopping ($n without an end); keeper and gateway-fabric are running again"; fi
fi
say "layout with the new bundle (running containers are not touched)"
bash "$NEW/install/install.sh" "$SITE" layout >> "$LOG" 2>&1
dc config -q >> "$LOG" 2>&1
# the gateway may be stopped before the new one is created: an image that is not there has to be found before that
IMAGE="$(dc config --format json | gateway_image)"
docker image inspect "$IMAGE" >/dev/null 2>&1 || { say "the image of the new gateway, $IMAGE, is not on this machine"; exit 1; }
# `config` is not run: it only rewrites control/snapshots/pool.yaml (input of `start` and `fabric`); the running configuration is
# pool/config/config.yaml, which stays, and the compiler of the new package writes the same snapshot (measured in the rehearsal).

# ------------------------------------------------------------------------------------------------- 4. the containers
AUTHZ=
if [ "$KIND" = egress ] && [ "$(exe_in gateway-authz)" != "$(sum "$ROOT/bin/gateway-authz")" ]; then AUTHZ=1; fi
# Where gateway-authz changes too: stop the gateway, restart gateway-authz, then bring up the new gateway, one after the other.
# gateway-authz must be up BEFORE the new gateway starts: a gateway that asks for a name while it does not resolve keeps that "no such
# name" for as long as the resolver says (often an hour) and answers 503 meanwhile; a restart of the gateway clears it (ADR-0010, SH-15).
# Restarting gateway-authz while the old gateway still serves would be a second gap.
if [ -n "$AUTHZ" ]; then
  say "stop agentgateway (new requests may still be served for about 5 s, or not; those still running $DRAIN after that are cut)"
  dc_bounded stop agentgateway >> "$LOG" 2>&1
  say "the gateway has exited: restart gateway-authz"
  docker restart "$(cid gateway-authz)" >> "$LOG" 2>&1
  running gateway-authz || { say "gateway-authz is not running"; exit 1; }
  say "gateway-authz restarted: create and start the new gateway"
else
  say "recreate agentgateway (new requests may still be served for about 5 s, or not; those still running $DRAIN after that are cut)"
fi
dc_bounded up -d --no-deps --pull never agentgateway >> "$LOG" 2>&1
say "docker compose up returned"
follow_addresses
gateway_back "$GATEWAY_BOUND" || { say "the gateway did not come back within $GATEWAY_BOUND s"; exit 1; }
say "the gateway answers again with the same configuration ${DUMP0:0:12}"
CALL=0; caller_check || CALL=$?
[ "$CALL" != 2 ] || { say "the gateway did not come back from the restart"; exit 1; }
start_host_processes
say "keeper${FABRIC:+ and gateway-fabric} started"
wait_keeper || { say "the keeper does not say whole / IN_SYNC"; exit 1; }
say "keeper whole / IN_SYNC"
CHANGING=

# ------------------------------------------------------------------------------------------------- 5. what is running now
FAILED=()
check() { local what="$1"; shift; if "$@"; then say "ok    $what"; else say "FAIL  $what"; FAILED+=("$what"); fi; }
[ -z "${SWAP_CALLER_CHECK:-}" ] || check "a call with a token goes through" [ "$CALL" = 0 ]
PID="$(docker inspect -f '{{.State.Pid}}' "$(cid agentgateway)")"
LIMIT="$(awk '/Max open files/{print $4"/"$5}' "/proc/$PID/limits" 2>/dev/null || echo unreadable)"
if grep -q 'nofile: {soft: 65536, hard: 65536}' "$NEW/compose/compose.yml"; then check "gateway limit $LIMIT (wants 65536/65536)" [ "$LIMIT" = 65536/65536 ]
else say "note  gateway limit $LIMIT (this package sets none)"; fi
WANTS="$(dc config --format json | python3 -I -c 'import json,sys; print((json.load(sys.stdin)["services"]["agentgateway"].get("environment") or {}).get("CONNECTION_TERMINATION_DEADLINE", ""))')"
WAITS="$(waits)" || WAITS=unreadable
if [ -n "$WANTS" ]; then check "the gateway will wait $WAITS for requests in flight when it is stopped (wants $WANTS)" [ "$WAITS" = "$WANTS" ]
else say "note  the gateway will wait $WAITS for requests in flight when it is stopped (this package sets nothing)"; fi
[ "$KIND" != egress ] || check "gateway-authz runs the new package's program" [ "$(exe_in gateway-authz)" = "$(sum "$NEW/bin/gateway-authz")" ]
pexe() { local p; p="$(systemctl show -p MainPID --value "$1")"; sum "/proc/$p/exe" 2>/dev/null; }
check "keeper runs the new package's gateway-control" [ "$(pexe "$KEEPER")" = "$(sum "$NEW/bin/gateway-control")" ]
[ -z "$FABRIC" ] || check "gateway-fabric runs the new package's program" [ "$(pexe "$FAB")" = "$(sum "$NEW/bin/gateway-fabric")" ]
AFTER="$(containers)"
touched="$( { join <(awk '{print $1, $2, $3}' <<<"$BEFORE") <(awk '{print $1, $2, $3}' <<<"$AFTER") \
              | awk '$2!=$4{print $1":recreated";next} $3!=$5{print $1":restarted"}'; } | tr '\n' ' ')"
say "containers: ${touched:-none touched}"
others="$(tr ' ' '\n' <<<"$touched" | grep -Ev "^(agentgateway:recreated|${AUTHZ:+gateway-authz:restarted|}agentgateway:restarted|)\$" | tr '\n' ' ' || true)"
check "no other container recreated or restarted" [ -z "${others// /}" ]
check "same set of containers" [ "$(awk '{print $1}' <<<"$BEFORE")" = "$(awk '{print $1}' <<<"$AFTER")" ]
check "addresses unchanged" [ "$(addresses)" = "$(awk '$4=="true"{print $1, $7}' <<<"$BEFORE")" ]
check "config.yaml unchanged" [ "$(sum "$ROOT/pool/config/config.yaml")" = "$CONFIG0" ]
check "release history unchanged" [ "$(history_sum)" = "$HISTORY0" ]
check "the gateway reports the same configuration" [ "$(dump_digest)" = "$DUMP0" ]
STALE1="$(stale)" || STALE1="the-dry-run-failed"
check "the next 'up' would recreate nothing that it would not have before (now: ${STALE1:-nothing})" \
  [ -z "$(comm -23 <(tr ' ' '\n' <<<"$STALE1" | grep . || true) <(tr ' ' '\n' <<<"$STALE0" | grep . | grep -v -- '-agentgateway-1$' || true))" ]
if [ -n "$FABRIC" ]; then
  check "Fabric generation is still $GEN0" [ "$(generation)" = "$GEN0" ]
  if [ -n "$STATUS0" ]; then check "gateway-fabric's status port answers as before" [ "$(status_port)" = "$STATUS0" ]
  else say "note  gateway-fabric's status port was not asked (no FABRIC_OPS_PORT, or the console's certificate is not readable here)"; fi
fi
if [ ${#FAILED[@]} -gt 0 ]; then
  say "SWAPPED AND SERVING, but ${#FAILED[@]} check(s) failed. Nothing was put back. Log: $LOG ; copy: $BACKUP"; exit 6
fi
say "DONE. Way back: the same command with the old bundle. Log: $LOG"
