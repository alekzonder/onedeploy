#!/usr/bin/env bash
# The local demo (make demo): the whole of onedeploy on the docker of this
# machine. A master with automation, notifications (the repo's fake
# onenotify) and a secrets provider; two agents, demo-testing and
# demo-production, each with its own state directory, serving the
# environments testing (deploy: auto) and production (deploy: approve,
# after: testing) of the product onedeploy-demo; the docker module. The
# master makes the releases itself from the repo's test registry: the
# description image onedeploy-demo/deploy-config holds the product file
# /.onedeploy.yaml, the service web follows the image onedeploy-demo/app
# (and so does static, which keeps one earlier version running beside the
# current one: keep_versions: 1, a compose project per version), and
# the demo plays the builder with "docker build --label", "docker push"
# and a report posted with curl and a publisher token. The master starts
# with "release: approve" (a person makes the first release) and is
# restarted with "release: auto". The secrets come from OpenBao when the
# image openbao/openbao is present, else from the repo's KV v2 stand-in
# (internal/testmods/openbao).
#
# The machine may run other containers: every docker object the demo makes
# is named onedeploy-demo* (the product is onedeploy-demo), and it removes
# only those, by exact name or an anchored name filter, never with a prune.
# No image has to be present and nothing is pulled from outside: the
# service is built on busybox:1.37 when that image is present, else on
# onedeploy-demo-base:local, built FROM scratch from the host's static
# busybox; the description image is FROM scratch; the docker module pulls
# the service's images from the demo's own registry on loopback.
# Everything else lives in one temporary directory, removed on exit.
#
# The values of the secrets and the publisher token are random per run and
# never printed: the demo compares the sha256 sums of the secrets, and at
# the end searches every log, the notifications and its own output for
# them and for the user's and the agents' tokens.
set -euo pipefail

PREFIX=onedeploy-demo
PRODUCT=onedeploy-demo
SERVICE=web
STATIC=static # the same image as web, keep_versions: 1
SECRET=db_password
# The registry:2 container and its volume of earlier versions of the demo:
# removed when an earlier run left them.
OLD_REGISTRY_VOLUME=onedeploy-demo-registry
BAO_CONTAINER=onedeploy-demo-openbao  # only when openbao/openbao is present
BAO_IMAGE=openbao/openbao             # never pulled, never removed
BUSYBOX_IMAGE=busybox:1.37            # the base when it is present; never removed
BUILT_BASE=onedeploy-demo-base:local  # else this, built from the host's busybox
APPLETS="sh mkdir chmod httpd wget sleep test echo false cat sha256sum"
NO_BASE="nothing is pulled: make the image $BUSYBOX_IMAGE present, or install a statically linked busybox (Debian and Ubuntu: busybox-static) in PATH to build $BUILT_BASE from"
WAIT=10 # registry.wait of the product, in seconds
ROOT=$(cd "$(dirname "$0")/.." && pwd)
# The names of the containers and networks the demo makes (and the registry
# container of earlier versions): other objects whose names merely start
# with onedeploy-demo are left alone.
# A version of static has a compose project of its own:
# <product>_<env>_static_<slot>.
OWN_CONTAINERS="^${PREFIX}(_(testing|production)_${SERVICE}-app-[0-9]+|_(testing|production)_${STATIC}_[a-z0-9-]+-app-[0-9]+|-openbao|-registry)$"
OWN_NETWORKS="^${PREFIX}_(testing|production)_(${SERVICE}|${STATIC}_[a-z0-9-]+)_default$"

WORK=""
MASTER_PID=""
MASTER_ADDR=""
AGENT_TESTING_PID=""
AGENT_PRODUCTION_PID=""
REGISTRY_PID=""
BAO_PID=""
IMAGE=""        # the service's image, without a tag
DESCRIPTION=""  # the description image, without a tag
BASE=""         # the image the service is built on
HOST_BUSYBOX="" # the busybox BUILT_BASE is built from
BAO_ADDR=""
BAO_MOUNT=""
NOTES=0         # the notifications seen up to the last mark
# The values of the secret, by environment and version (index 0 unused).
SECRET_TESTING=("")
SECRET_PRODUCTION=("")
# The container of each version of static, by "<env>/<version>", as
# expect_slots saw it last.
declare -A SLOT_ID=()

step() { show "" "==> $*"; }
info() { show "    $*"; }
die() {
	printf '\nlocal-demo: FAILED: %s\n' "$*" >&2
	exit 1
}

# show prints its arguments, a line each, and keeps them in the demo's own
# output, which the end searches for the values of the secrets.
show() {
	printf '%s\n' "$@"
	if [ -n "$WORK" ] && [ -d "$WORK" ]; then
		printf '%s\n' "$@" >>"$WORK/output.log"
	fi
}

# --- docker objects, all named onedeploy-demo* ---------------------------

remove_containers() {
	local c
	for c in $(docker ps -a --filter "name=^${PREFIX}" --format '{{.Names}}' | grep -E "$OWN_CONTAINERS" || true); do
		info "remove container $c"
		docker rm -f "$c" >/dev/null || true
	done
}

remove_networks() {
	local n
	for n in $(docker network ls --filter "name=^${PREFIX}" --format '{{.Name}}' | grep -E "$OWN_NETWORKS" || true); do
		info "remove network $n"
		docker network rm "$n" >/dev/null || true
	done
}

remove_volume() {
	if docker volume inspect "$OLD_REGISTRY_VOLUME" >/dev/null 2>&1; then
		info "remove volume $OLD_REGISTRY_VOLUME"
		docker volume rm "$OLD_REGISTRY_VOLUME" >/dev/null || true
	fi
}

# demo_tags lists the tags of the images the demo builds: those of this
# run and those of an earlier run (another registry port), the release
# images of earlier versions of the demo included.
demo_tags() {
	docker image ls --format '{{.Repository}}:{{.Tag}}' |
		grep -E "^127\.0\.0\.1:[0-9]+/${PREFIX}/((app|deploy-config):([0-9]+|latest)|release:(r[0-9]+|latest))$" || true
}

# remove_images removes the images of the demo by their exact tags, then
# the base the demo built.
remove_images() {
	local tag
	for tag in $(demo_tags); do
		info "remove image $tag"
		docker image rm "$tag" >/dev/null || true
	done
	if docker image inspect "$BUILT_BASE" >/dev/null 2>&1; then
		info "remove image $BUILT_BASE"
		docker image rm "$BUILT_BASE" >/dev/null || true
	fi
}

remove_docker_objects() {
	remove_containers
	remove_networks
	remove_volume
	remove_images
}

# own_child reports whether pid is still a child of this script running
# one of the demo's programs, so that a signal never reaches a process
# that took over a reused pid.
own_child() {
	local pid=$1 ppid args
	ppid=$(ps -o ppid= -p "$pid" 2>/dev/null | tr -d ' ') || return 1
	args=$(ps -o args= -p "$pid" 2>/dev/null) || return 1
	[ "$ppid" = "$$" ] && case "$args" in
	"$WORK/bin/onedeploy "* | "$WORK/bin/onedeploy-test-registry "* | "$WORK/bin/onedeploy-test-openbao "*) true ;;
	*) false ;;
	esac
}

# stop_process sends SIGTERM to a process the demo started and waits for it
# to end, at most 20 seconds; then it sends SIGKILL to that pid, if it is
# still the demo's own child.
stop_process() {
	local pid=$1 what=$2 end
	if [ -n "$pid" ] && own_child "$pid"; then
		info "stop the $what (pid $pid)"
		kill -TERM "$pid" 2>/dev/null || true
		end=$((SECONDS + 20))
		while own_child "$pid" && [ "$(ps -o stat= -p "$pid" 2>/dev/null | cut -c1)" != Z ] && [ "$SECONDS" -lt "$end" ]; do
			sleep 0.2
		done
		if own_child "$pid" && [ "$(ps -o stat= -p "$pid" 2>/dev/null | cut -c1)" != Z ]; then
			info "the $what did not stop within 20s: SIGKILL (pid $pid)"
			kill -KILL "$pid" 2>/dev/null || true
		fi
		wait "$pid" 2>/dev/null || true
	fi
	if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
		printf 'local-demo: the %s (pid %s) is still running\n' "$what" "$pid" >&2
		return 1
	fi
}

# left_behind prints every docker object of the demo that still exists.
left_behind() {
	docker ps -a --filter "name=^${PREFIX}" --format '{{.Names}}' | grep -E "$OWN_CONTAINERS" | sed 's/^/container /'
	docker network ls --filter "name=^${PREFIX}" --format '{{.Name}}' | grep -E "$OWN_NETWORKS" | sed 's/^/network /'
	if docker volume inspect "$OLD_REGISTRY_VOLUME" >/dev/null 2>&1; then
		echo "volume $OLD_REGISTRY_VOLUME"
	fi
	demo_tags | sed 's/^/image /'
	if docker image inspect "$BUILT_BASE" >/dev/null 2>&1; then
		echo "image $BUILT_BASE"
	fi
	true
}

cleanup() {
	local code=$? left
	set +e
	# A second Ctrl-C must not stop the clean-up half way.
	trap - EXIT
	trap '' INT TERM
	step "clean up"
	stop_process "$AGENT_TESTING_PID" "agent demo-testing" || code=1
	stop_process "$AGENT_PRODUCTION_PID" "agent demo-production" || code=1
	stop_process "$MASTER_PID" master || code=1
	stop_process "$REGISTRY_PID" registry || code=1
	stop_process "$BAO_PID" "OpenBao stand-in" || code=1
	remove_docker_objects
	if [ -n "$WORK" ] && pgrep -f "$WORK/bin/onedeploy" >/dev/null 2>&1; then
		printf 'local-demo: processes of the demo are still running:\n' >&2
		pgrep -af "$WORK/bin/onedeploy" >&2
		code=1
	fi
	if [ -n "$WORK" ]; then
		rm -rf "$WORK"
	fi
	left=$(left_behind)
	if [ -n "$left" ]; then
		printf 'local-demo: docker objects left behind:\n%s\n' "$left" >&2
		code=1
	fi
	if [ "$code" -eq 0 ]; then
		printf '\nlocal-demo: OK\n'
	else
		printf '\nlocal-demo: exit %d\n' "$code" >&2
	fi
	exit "$code"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# --- helpers ----------------------------------------------------------------

od() { "$WORK/bin/onedeploy" "$@"; }

# run_od runs a client command, shows its output and fails the demo when
# it fails; the output is in $OUT.
OUT=""
run_od() {
	if ! OUT=$(od "$@" 2>&1); then
		show "$OUT"
		die "onedeploy $* failed"
	fi
	show "$OUT"
}

# wait_for runs a command until it succeeds, for at most $1 seconds.
wait_for() {
	local seconds=$1 what=$2
	shift 2
	local end=$((SECONDS + seconds))
	until "$@" >/dev/null 2>&1; do
		if [ "$SECONDS" -ge "$end" ]; then
			die "timed out after ${seconds}s waiting for $what"
		fi
		sleep 0.3
	done
}

# expect_in fails unless the text holds the string.
expect_in() {
	local text=$1 want=$2 what=$3
	case "$text" in
	*"$want"*) info "ok: $what" ;;
	*) die "$what: expected \"$want\" in:
$text" ;;
	esac
}

# expect_not_in fails when the text holds the string.
expect_not_in() {
	local text=$1 unwanted=$2 what=$3
	case "$text" in
	*"$unwanted"*) die "$what: did not expect \"$unwanted\" in:
$text" ;;
	*) info "ok: $what" ;;
	esac
}

# random_value prints 32 random hex characters.
random_value() { head -c 32 /dev/urandom | sha256sum | cut -c1-32; }

# sha_of prints the sha256 of a value (given as an argument to a shell
# function, so that it is on no command line).
sha_of() { printf '%s' "$1" | sha256sum | cut -d' ' -f1; }

# status_head is the head line of the status of an environment.
status_head() {
	local out
	out=$(od status "$PRODUCT" "$1" 2>/dev/null) || return 1
	printf '%s\n' "${out%%$'\n'*}"
}

# head_matches checks the head line of the status of env against an
# extended regular expression.
# shellcheck disable=SC2329,SC2317 # only passed by name to wait_for
head_matches() {
	local line
	line=$(status_head "$1") || return 1
	grep -Eq -- "$2" <<<"$line"
}

# wait_status waits until the head line of the status of env matches the
# regular expression, then shows the status.
wait_status() {
	local env=$1 re=$2 what=$3
	wait_for 120 "$what" head_matches "$env" "$re"
	run_od status "$PRODUCT" "$env"
	info "ok: $what"
}

# ready_plan prints the id of the ready plan of automation of the source on
# env; nothing when there is none.
ready_plan() {
	od plans "$PRODUCT" "$1" | awk -v src="$2" '
		{ line = $0; sub(/^[0-9]+ +[^ ]+ +[^ ]+ +[^ ]+ +[^ ]+ +/, "", line) }
		line ~ ("^" src " +ready +automation *$") && !found { print $1; found = 1 }'
}

# shellcheck disable=SC2329,SC2317 # only passed by name to wait_for
has_ready_plan() { [ -n "$(ready_plan "$1" "$2")" ]; }

# plan_of prints the id of the newest plan of the source on env.
plan_of() {
	od plans "$PRODUCT" "$1" | awk -v src="$2" '
		{ line = $0; sub(/^[0-9]+ +[^ ]+ +[^ ]+ +[^ ]+ +[^ ]+ +/, "", line) }
		line ~ ("^" src " ") && !found { print $1; found = 1 }'
}

# newest_deployment is the newest line of the deployments of env.
newest_deployment() { od deployments "$PRODUCT" "$1" | sed -n 2p; }

# --- logs ----------------------------------------------------------------------

# The negative checks of the demo ("nothing happened") wait first for a
# positive sign that the thing that could have happened had its chance: a
# line of the master's log (at debug) or of the registry's, logged after a
# position taken before the trigger.

master_log() { printf '%s/master/server.log' "$WORK"; }

lines_of() { wc -l <"$1"; }

# line_after prints the number of the first line of the file after line
# from that holds every one of the fixed strings; nothing when none does.
line_after() {
	local file=$1 from=$2
	shift 2
	awk -v from="$from" -v parts="$(printf '%s\034' "$@")" '
		BEGIN { n = split(parts, p, "\034") - 1 }
		NR > from {
			ok = 1
			for (i = 1; i <= n; i++) if (index($0, p[i]) == 0) ok = 0
			if (ok) { print NR; exit }
		}' "$file"
}

has_line_after() { [ -n "$(line_after "$@")" ]; }

# wait_line_after waits until the file has such a line after line from and
# sets LINE to its number.
LINE=0
wait_line_after() {
	local seconds=$1 what=$2
	shift 2
	wait_for "$seconds" "$what" has_line_after "$@"
	LINE=$(line_after "$@")
}

# looks counts the looks of the master at the registry in the registry's
# log: every look asks for the digest of the description's tag latest.
# Every read of that tag is counted, a person's "release next" (and
# "release create") included: no such command may run inside a wait_looks
# window.
looks() { grep -cE " (GET|HEAD) /v2/${PREFIX}/deploy-config/manifests/latest " "$WORK/registry/registry.log" || true; }

# shellcheck disable=SC2329,SC2317 # only passed by name to wait_for
looks_grew() { [ "$(looks)" -ge "$(($1 + $2))" ]; }

# wait_looks waits until the master looked at the registry n more times
# than the count given.
wait_looks() {
	local from=$1 n=$2
	wait_for 60 "$n more looks of the master at the registry" looks_grew "$from" "$n"
	info "ok: the master looked at the registry $(($(looks) - from)) more times (the registry's log)"
}

# --- notifications -----------------------------------------------------------

notes_count() { find "$WORK/notify/calls" -type f 2>/dev/null | wc -l; }

# new_notes lists the call files of the notifications since the last mark.
new_notes() { find "$WORK/notify/calls" -type f 2>/dev/null | sort | tail -n +"$((NOTES + 1))"; }

title_of() { sed -n 's/^arg: --title=//p' "$1"; }

# notes_since prints the titles of the notifications since the last mark,
# then marks.
notes_since() {
	local f
	for f in $(new_notes); do
		info "notified: $(title_of "$f")"
	done
	NOTES=$(notes_count)
}

# count_notes counts the notifications since the last mark with the title
# and, when given, a line of the text (exactly).
count_notes() {
	local title=$1 line=${2:-} f n=0
	for f in $(new_notes); do
		[ "$(title_of "$f")" = "$title" ] || continue
		if [ -n "$line" ] && ! grep -qxF -- "$line" <<<"$(sed '1,/^stdin:$/d' "$f")"; then
			continue
		fi
		n=$((n + 1))
	done
	echo "$n"
}

# shellcheck disable=SC2329,SC2317 # only passed by name to wait_for
has_note() { [ "$(count_notes "$@")" -ge 1 ]; }

# expect_note waits until a notification since the last mark has the
# title (and the line).
expect_note() {
	local title=$1 line=${2:-}
	wait_for 30 "the notification \"$title\"${line:+ with \"$line\"}" has_note "$title" "$line"
	info "ok: notified \"$title\"${line:+ with \"$line\"}"
}

# --- the service --------------------------------------------------------------

# expect_serving checks that the one container of env runs the image of
# the version, answers the version over HTTP and has the file of the
# secret whose sha256 is given.
expect_serving() {
	local env=$1 version=$2 want_sha=$3 c image answer sha n=0
	local project="${PRODUCT}_${env}_${SERVICE}"
	for c in $(docker ps --filter "label=com.docker.compose.project=${project}" --format '{{.Names}}'); do
		case "$c" in "${PREFIX}"*) ;; *) die "container $c of the project is not named ${PREFIX}*" ;; esac
		image=$(docker inspect -f '{{.Config.Image}}' "$c")
		answer=$(docker exec "$c" wget -qO- http://127.0.0.1:3000/ 2>/dev/null || true)
		sha=$(docker exec "$c" sha256sum "/run/secrets/$SECRET" 2>/dev/null | cut -d' ' -f1 || true)
		info "$c: image $image, answers \"$answer\", sha256 of /run/secrets/$SECRET ${sha:0:16}…"
		[ "$image" = "$IMAGE:$version" ] || die "$c runs $image, expected $IMAGE:$version"
		[ "$answer" = "$version" ] || die "$c answers \"$answer\", expected \"$version\""
		[ "$sha" = "$want_sha" ] || die "$c: the file of the secret is not the value of the version the plan took"
		n=$((n + 1))
	done
	[ "$n" -eq 1 ] || die "$n containers of $project serve, expected 1"
	info "ok: $env serves version $version with the secret's value"
}

# sorted_words prints its words sorted, unique, on one line.
sorted_words() { tr ' ' '\n' <<<"$*" | sed '/^$/d' | sort -u | tr '\n' ' '; }

# expect_slots checks that the versions of static on env are exactly those
# given: the compose project ${PRODUCT}_<env>_static_<version> of each has
# one running container, which answers its version over HTTP, and no other
# project of static has a container. It notes the containers in SLOT_ID.
expect_slots() {
	local env=$1 versions=$2 v c project projects="" want="" answer n
	for c in $(docker ps -a --filter "name=^${PREFIX}_${env}_${STATIC}_" --format '{{.Names}}'); do
		projects="$projects $(docker inspect -f '{{index .Config.Labels "com.docker.compose.project"}}' "$c")"
	done
	for v in $versions; do
		want="$want ${PRODUCT}_${env}_${STATIC}_$v"
	done
	projects=$(sorted_words "$projects")
	want=$(sorted_words "$want")
	[ "$projects" = "$want" ] || die "the projects of $STATIC on $env are \"$projects\", expected \"$want\""
	for v in $versions; do
		project="${PRODUCT}_${env}_${STATIC}_$v"
		n=0
		for c in $(docker ps --filter "label=com.docker.compose.project=${project}" --format '{{.Names}}'); do
			case "$c" in "${PREFIX}"*) ;; *) die "container $c of the project is not named ${PREFIX}*" ;; esac
			answer=$(docker exec "$c" wget -qO- http://127.0.0.1:3000/ 2>/dev/null || true)
			info "$c: answers \"$answer\""
			[ "$answer" = "$v" ] || die "$c answers \"$answer\", expected \"$v\""
			SLOT_ID["$env/$v"]=$(docker inspect -f '{{.Id}}' "$c")
			n=$((n + 1))
		done
		[ "$n" -eq 1 ] || die "$n containers of $project run, expected 1"
	done
	info "ok: $STATIC runs versions $versions on $env, each in its own slot"
}

# --- the builder, played by docker and curl ---------------------------------

# commit_of is the commit of run n of the builder (40 hex characters);
# short_of its first 7 characters, as onedeploy shows a commit.
commit_of() { printf 'onedeploy demo commit %s' "$1" | sha1sum | cut -c1-40; }
short_of() { commit_of "$1" | cut -c1-7; }

# service_params are the params of web and of static.
service_params() {
	cat <<EOF
    params:
      port: 3000
      replicas: 1
      healthcheck:
        test: ["CMD", "wget", "-qO-", "http://127.0.0.1:3000/"]
        interval: 1s
        timeout: 1s
        retries: 1
        start_period: 15s
      stop_grace: 2s
      drain: { wait: 1s }
      rollout: { strategy: rolling, timeout: 60s, settle: 1s }
EOF
}

# product_file writes the product file .onedeploy.yaml; with "broken" the
# service web has no artifact, which a service in an environment needs.
# static runs the same image with the same params, without the secret, and
# keeps one earlier version running beside the current one.
product_file() {
	local artifact="artifact: { ref: ${IMAGE} }"
	if [ "${1:-}" = broken ]; then
		artifact="# no artifact"
	fi
	cat <<EOF
product: ${PRODUCT}
services:
  ${SERVICE}:
    module: docker
    ${artifact}
    secrets: [${SECRET}]
$(service_params)
    environments:
      testing: {}
      production: {}
  ${STATIC}:
    module: docker
    artifact: { ref: ${IMAGE} }
    keep_versions: 1
$(service_params)
    environments:
      testing: {}
      production: {}
EOF
}

# push_tags pushes the version tag of an image, then latest, as the
# builder does.
push_tags() {
	local ref=$1 version=$2
	docker push -q "$ref:$version" >/dev/null || die "docker push of $ref:$version failed"
	docker push -q "$ref:latest" >/dev/null || die "docker push of $ref:latest failed"
	info "pushed $ref:$version and :latest"
}

# push_app builds version n of the service from commit c with the labels
# of the builder (modified: true or false) and pushes it.
push_app() {
	local version=$1 commit=$2 modified=${3:-false}
	docker build -q --pull=false --target app --build-arg "BASE=$BASE" --build-arg "VERSION=$version" \
		--build-arg "REVISION=$commit" \
		--label "org.opencontainers.image.version=$version" --label "org.opencontainers.image.revision=$commit" \
		--label "io.onebuilder.build=$SERVICE" --label "io.onebuilder.modified=$modified" \
		-t "$IMAGE:$version" -t "$IMAGE:latest" "$ROOT/cmd/onedeploy-docker/testdata/e2e" >/dev/null ||
		die "docker build of $IMAGE:$version failed"
	push_tags "$IMAGE" "$version"
}

# push_description builds version n of the description image (FROM
# scratch, the product file as /.onedeploy.yaml) from commit c and pushes
# it; "broken" gives it a product file that cannot make a release.
push_description() {
	local version=$1 commit=$2 kind=${3:-} dir="$WORK/description-$1"
	mkdir -p "$dir"
	product_file "$kind" >"$dir/.onedeploy.yaml"
	printf 'FROM scratch\nCOPY .onedeploy.yaml /.onedeploy.yaml\n' >"$dir/Dockerfile"
	docker build -q --pull=false \
		--label "org.opencontainers.image.version=$version" --label "org.opencontainers.image.revision=$commit" \
		--label "io.onebuilder.build=deploy-config" --label "io.onebuilder.modified=false" \
		-t "$DESCRIPTION:$version" -t "$DESCRIPTION:latest" "$dir" >/dev/null ||
		die "docker build of $DESCRIPTION:$version failed"
	push_tags "$DESCRIPTION" "$version"
}

# build_json is one build of a report: name, module, status, version.
build_json() {
	local name=$1 module=$2 status=$3 version=$4 commit=$5 ref=$6
	case "$status" in
	built) printf '{"config":"%s","build":"%s","module":"%s","status":"built","version":"%s","revision":"%s","ref":"%s:%s","duration_ms":1200,"modified":false}' \
		"$PRODUCT" "$name" "$module" "$version" "$commit" "$ref" "$version" ;;
	skipped) printf '{"config":"%s","build":"%s","module":"%s","status":"skipped","duration_ms":0}' "$PRODUCT" "$name" "$module" ;;
	*) printf '{"config":"%s","build":"%s","module":"%s","status":"%s","stage":"test","error":"exit code 1","attempt":1,"attempts":3,"duration_ms":300}' \
		"$PRODUCT" "$name" "$module" "$status" ;;
	esac
}

# report posts the report of run n of the builder, a complete run on the
# commit of n that names the builds web (status, version) and docs
# (status), with the publisher token; the token is in a file of mode
# 0600, sent by curl -H @file, never on a command line.
report() {
	local n=$1 web=$2 version=$3 docs=$4 file="$WORK/builder/report-$1.json" answer
	printf '{"format":1,"config":"%s","revision":"%s","subject":"demo commit %s","source":"repository","complete":true,"builds":[%s,%s]}\n' \
		"$PRODUCT" "$(commit_of "$n")" "$n" \
		"$(build_json "$SERVICE" docker "$web" "$version" "$(commit_of "$n")" "$IMAGE")" \
		"$(build_json docs command "$docs" "$n" "$(commit_of "$n")" docs)" >"$file"
	answer=$(curl -sf -H "@$WORK/builder/header" --data-binary "@$file" \
		"http://$MASTER_ADDR/api/v1/products/$PRODUCT/builds/report") ||
		die "the report of commit $(short_of "$n") was not taken"
	info "reported commit $(short_of "$n"): web $web, docs $docs; the master answered $answer"
}

# next_has runs "release next" and checks that its output holds the
# string; the output is in $NEXT. A look of the master within 2 s of the
# one before is served late, so "release next" may show the set of that
# look for a moment.
NEXT=""
# shellcheck disable=SC2329,SC2317 # only passed by name to wait_for
next_has() { NEXT=$(od release next "$PRODUCT" 2>&1) && [[ "$NEXT" == *"$1"* ]]; }

# expect_next waits until "release next" says the string, then shows it.
expect_next() {
	local want=$1 what=$2
	wait_for 30 "release next to say \"$want\"" next_has "$want"
	show "$NEXT"
	OUT=$NEXT
	info "ok: $what"
}

releases_count() { od releases "$PRODUCT" | grep -cE '^[0-9]+ ' || true; }

# shellcheck disable=SC2329,SC2317 # only passed by name to wait_for
latest_release_is() {
	local out
	out=$(od release show "$PRODUCT" latest 2>/dev/null) || return 1
	grep -Eq "^release $1 of ${PRODUCT} " <<<"${out%%$'\n'*}"
}

# wait_release waits until release n exists, shows it and checks how it was
# made.
wait_release() {
	local n=$1 made=$2
	wait_for 60 "the master to make release $n" latest_release_is "$n"
	run_od release show "$PRODUCT" "$n"
	expect_in "${OUT%%$'\n'*}" "release $n of ${PRODUCT}  $made" "release $n was $made"
}

# --- secrets -----------------------------------------------------------------

secret_path() { printf 'onedeploy/%s/%s/%s/%s' "$PRODUCT" "$1" "$SERVICE" "$SECRET"; }

# bao_write writes a value as the next version of the secret of env, with
# the KV v2 write of OpenBao. The value and the token go through files,
# never on a command line.
bao_write() {
	local env=$1 value=$2 body="$WORK/openbao/body.json"
	(umask 077 && printf '{"data":{"value":"%s"}}' "$value" >"$body")
	curl -sf -H "@$WORK/openbao/header" --data-binary "@$body" \
		"$BAO_ADDR/v1/$BAO_MOUNT/data/$(secret_path "$env")" >/dev/null ||
		die "writing the secret of $env to the secrets provider failed"
	rm -f "$body"
}

# secret_version_is checks the version of the secret the desired revision
# of env names.
# shellcheck disable=SC2329,SC2317 # only passed by name to wait_for
secret_version_is() {
	local out
	out=$(od state get "$PRODUCT" "$1") || return 1
	grep -qx -- "  *${SECRET}: $2" <<<"$out"
}

secrets_dir_of() { printf '%s/agent-%s/state/services/%s/%s/%s.secrets/%s' "$WORK" "$1" "$PRODUCT" "$1" "$SERVICE" "$SECRET"; }

version_files() { (cd "$(secrets_dir_of "$1")" && find . -mindepth 1 -maxdepth 1 | sed 's|^\./||' | sort -n | tr '\n' ' ' | sed 's/ $//'); }

version_files_are() { [ "$(version_files "$1")" = "$2" ]; }

# --- the stages ----------------------------------------------------------------

check_tools() {
	step "check the tools, docker and the base image"
	local tool applet
	for tool in go docker curl sha1sum sha256sum pgrep ps find awk; do
		command -v "$tool" >/dev/null 2>&1 || die "$tool is not installed; the demo needs go, docker, curl, sha1sum, sha256sum, pgrep, ps, find and awk"
	done
	docker compose version >/dev/null 2>&1 || die "the docker compose plugin is missing (docker compose version)"
	docker info >/dev/null 2>&1 || die "docker does not answer (docker info)"
	if docker image inspect "$BUSYBOX_IMAGE" >/dev/null 2>&1; then
		BASE=$BUSYBOX_IMAGE
		info "base image: $BASE"
		return
	fi
	HOST_BUSYBOX=$(command -v busybox) ||
		die "no base image: $BUSYBOX_IMAGE is not present and there is no busybox in PATH; $NO_BASE"
	local applets
	applets=$("$HOST_BUSYBOX" --list 2>/dev/null) || die "$HOST_BUSYBOX is not BusyBox ($HOST_BUSYBOX --list failed); $NO_BASE"
	for applet in $APPLETS; do
		grep -qx -- "$applet" <<<"$applets" || die "$HOST_BUSYBOX has no applet $applet; $NO_BASE"
	done
	info "$BUSYBOX_IMAGE is not present: the base image $BUILT_BASE is built from $HOST_BUSYBOX"
}

build_all() {
	step "build onedeploy, the docker module, the test registry and the OpenBao stand-in"
	mkdir -p "$WORK/bin" "$WORK/modules"
	(cd "$ROOT" && CGO_ENABLED=0 go build -o "$WORK/bin/onedeploy" ./cmd/onedeploy)
	(cd "$ROOT" && CGO_ENABLED=0 go build -o "$WORK/modules/onedeploy-docker" ./cmd/onedeploy-docker)
	(cd "$ROOT" && CGO_ENABLED=0 go build -o "$WORK/bin/onedeploy-test-registry" ./internal/testmods/registry)
	(cd "$ROOT" && CGO_ENABLED=0 go build -o "$WORK/bin/onedeploy-test-openbao" ./internal/testmods/openbao)
	run_od version
	if [ -n "$BASE" ]; then
		return
	fi
	step "build the base image $BUILT_BASE FROM scratch from $HOST_BUSYBOX"
	mkdir -p "$WORK/base"
	cp "$HOST_BUSYBOX" "$WORK/base/busybox"
	docker build -q --pull=false -f "$ROOT/cmd/onedeploy-docker/testdata/base/Dockerfile" \
		-t "$BUILT_BASE" "$WORK/base" >/dev/null ||
		die "$HOST_BUSYBOX could not be built into a base image: it must be statically linked; $NO_BASE"
	docker run --rm --pull=never "$BUILT_BASE" /bin/busybox true ||
		die "$HOST_BUSYBOX does not run in an image FROM scratch: it must be statically linked; $NO_BASE"
	BASE=$BUILT_BASE
	local busybox_version
	busybox_version=$("$HOST_BUSYBOX" 2>/dev/null | head -n 1 || true)
	info "base image: built from $HOST_BUSYBOX ($busybox_version)"
}

start_registry() {
	step "start the test registry on a free loopback port"
	mkdir -p "$WORK/registry"
	# Started directly: $! must be the pid of the registry itself.
	"$WORK/bin/onedeploy-test-registry" --listen 127.0.0.1:0 --dir "$WORK/registry/data" \
		--addr-file "$WORK/registry/addr" 2>"$WORK/registry/registry.log" &
	REGISTRY_PID=$!
	wait_for 30 "the registry to listen" test -s "$WORK/registry/addr"
	local addr
	addr=$(head -n 1 "$WORK/registry/addr")
	case "$addr" in 127.0.0.1:*) ;; *) die "the registry listens on \"$addr\", not on 127.0.0.1" ;; esac
	info "registry: $addr (log: $WORK/registry/registry.log)"
	wait_for 30 "the registry" curl -sf "http://$addr/v2/"
	IMAGE="$addr/${PREFIX}/app"
	DESCRIPTION="$addr/${PREFIX}/deploy-config"
	info "the service follows $IMAGE; the description image is $DESCRIPTION"
	info "version 9 of the service is never built: the release that names it fails its checks"
}

# start_openbao starts the secrets provider: OpenBao in a dev server when
# its image is present, else the repo's KV v2 stand-in. The agents' token
# (token) reads values, and the demo writes with it; the master's
# (master-token) reads metadata only with the stand-in, as the policies of
# docs/secrets.md give it. OpenBao's dev server has one root token, of
# which master-token is a copy there.
start_openbao() {
	step "start the secrets provider"
	mkdir -p "$WORK/openbao"
	(umask 077 && random_value >"$WORK/openbao/token")
	(umask 077 && printf 'X-Vault-Token: %s\n' "$(cat "$WORK/openbao/token")" >"$WORK/openbao/header")
	if docker image inspect "$BAO_IMAGE" >/dev/null 2>&1; then
		(umask 077 && cp "$WORK/openbao/token" "$WORK/openbao/master-token")
		start_real_openbao
	else
		(umask 077 && random_value >"$WORK/openbao/master-token")
		info "secrets: $BAO_IMAGE is not present locally; using the repo's KV v2 stand-in"
		info "the master's token reads metadata only; the agents' token reads values"
		# Started directly: $! must be the pid of the stand-in itself.
		"$WORK/bin/onedeploy-test-openbao" --listen 127.0.0.1:0 --token-file "$WORK/openbao/token" \
			--metadata-token-file "$WORK/openbao/master-token" \
			--addr-file "$WORK/openbao/addr" 2>"$WORK/openbao/openbao.log" &
		BAO_PID=$!
		wait_for 30 "the OpenBao stand-in to listen" test -s "$WORK/openbao/addr"
		BAO_ADDR="http://$(head -n 1 "$WORK/openbao/addr")"
		BAO_MOUNT=kv
	fi
	case "$BAO_ADDR" in http://127.0.0.1:*) ;; *) die "the secrets provider is at \"$BAO_ADDR\", not on 127.0.0.1" ;; esac
	info "secrets provider: $BAO_ADDR, KV v2 mount $BAO_MOUNT"
}

# start_real_openbao runs OpenBao's dev server in the container
# onedeploy-demo-openbao, published on a free loopback port. Its dev mode
# mounts KV v2 at secret/.
#
# NOT EXERCISED: the machine this demo was written on has no image
# openbao/openbao (and nothing is pulled), so this branch never ran there.
# It is kept small: run with --pull=never, with the root token and the
# listen address (the image's dev-mode settings, named explicitly) in an
# --env-file of mode 0600, never on the command line; wait for
# /v1/sys/health; read the port. The rest of the demo is the same for both
# providers.
start_real_openbao() {
	info "secrets: $BAO_IMAGE is present; running its dev server in $BAO_CONTAINER"
	(umask 077 && printf 'BAO_DEV_ROOT_TOKEN_ID=%s\nBAO_DEV_LISTEN_ADDRESS=0.0.0.0:8200\n' \
		"$(cat "$WORK/openbao/token")" >"$WORK/openbao/env")
	docker run -d --pull=never --name "$BAO_CONTAINER" -p 127.0.0.1::8200 --env-file "$WORK/openbao/env" \
		"$BAO_IMAGE" server -dev >/dev/null || die "docker run of $BAO_IMAGE failed"
	local ports line port=""
	ports=$(docker port "$BAO_CONTAINER" 8200/tcp) || die "docker port of $BAO_CONTAINER failed"
	while IFS= read -r line; do
		case "$line" in 127.0.0.1:*)
			port=$line
			break
			;;
		esac
	done <<<"$ports"
	[ -n "$port" ] || die "$BAO_CONTAINER publishes no loopback port"
	BAO_ADDR="http://$port"
	BAO_MOUNT=secret
	wait_for 60 "OpenBao to answer" curl -sf "$BAO_ADDR/v1/sys/health"
}

write_first_secrets() {
	step "write version 1 of the secret $SECRET of both environments (random values, never shown)"
	SECRET_TESTING+=("$(random_value)")
	SECRET_PRODUCTION+=("$(random_value)")
	bao_write testing "${SECRET_TESTING[1]}"
	bao_write production "${SECRET_PRODUCTION[1]}"
	info "wrote $(secret_path testing) and $(secret_path production)"
}

# write_server_yaml writes the master's configuration with the release
# mode (approve or auto) and the listen address.
write_server_yaml() {
	local mode=$1 listen=$2
	cat >"$WORK/master/server.yaml" <<EOF
listen: ${listen}
tls: off
paths:
  data: data
log:
  level: debug
agent_timeout: 30s
products:
  ${PRODUCT}:
    release: ${mode}
    registry:
      description: ${DESCRIPTION}
      interval: 5s
      wait: ${WAIT}s
    environments:
      testing: { deploy: auto }
      production: { deploy: approve, after: testing }
notify:
  enabled: true
  command: ${ROOT}/internal/testmods/fakeonenotify/onenotify
  tags: [demo]
secrets:
  provider: openbao
  interval: 2s
  params:
    addr: ${BAO_ADDR}
    token_file: ${WORK}/openbao/master-token
    mount: ${BAO_MOUNT}
EOF
	run_od server validate -c "$WORK/master/server.yaml"
}

# run_master starts onedeploy server and waits until it listens.
run_master() {
	# Started directly, not through od: $! must be the pid of onedeploy itself.
	FAKE_ONENOTIFY_DIR="$WORK/notify" "$WORK/bin/onedeploy" server -c "$WORK/master/server.yaml" >>"$WORK/master/server.log" 2>&1 &
	MASTER_PID=$!
}

start_master() {
	step "write server.yaml: release: approve, the registry, automation, notifications, secrets"
	mkdir -p "$WORK/master" "$WORK/notify" "$WORK/builder"
	write_server_yaml approve 127.0.0.1:0

	step "create the tokens: a user, the two agents and the publisher (the builder's, for its reports)"
	USER_TOKEN=$(od server token create -c "$WORK/master/server.yaml" --kind user --name demo 2>/dev/null)
	local env
	for env in testing production; do
		mkdir -p "$WORK/agent-$env"
		(umask 077 && od server token create -c "$WORK/master/server.yaml" --kind agent --name "demo-$env" \
			--serve "$PRODUCT/$env" >"$WORK/agent-$env/agent.token" 2>/dev/null)
	done
	(umask 077 && od server token create -c "$WORK/master/server.yaml" --kind publisher --name "$PRODUCT" \
		>"$WORK/builder/report.token" 2>/dev/null)
	(umask 077 && printf 'Authorization: Bearer %s\nContent-Type: application/json\n' \
		"$(cat "$WORK/builder/report.token")" >"$WORK/builder/header")
	info "the publisher token is in $WORK/builder/report.token (mode 0600), as the builder's report.token_file"
	run_od server token list -c "$WORK/master/server.yaml"

	step "start onedeploy server (notifications go to the fake onenotify in $WORK/notify)"
	run_master
	wait_for 30 "the master to listen" grep -q 'msg=listening address=' "$WORK/master/server.log"
	MASTER_ADDR=$(awk 'match($0, /msg=listening address=[^ ]*/) { print substr($0, RSTART + 22, RLENGTH - 22); exit }' "$WORK/master/server.log")
	case "$MASTER_ADDR" in 127.0.0.1:*) ;; *) die "the master listens on \"$MASTER_ADDR\", not on 127.0.0.1" ;; esac
	info "the master listens on $MASTER_ADDR (log: $WORK/master/server.log)"
	info "the builder's report.url: http://$MASTER_ADDR/api/v1/products/$PRODUCT/builds/report"
	export ONEDEPLOY_SERVER="http://$MASTER_ADDR" ONEDEPLOY_TOKEN="$USER_TOKEN"
}

# shellcheck disable=SC2329,SC2317 # only passed by name to wait_for
agent_online() {
	local out
	out=$(od agents) || return 1
	grep -Eq "^$1 +online" <<<"$out"
}

start_agents() {
	local env pid
	for env in testing production; do
		step "start onedeploy agent demo-$env (serves $PRODUCT/$env, its own state directory)"
		cat >"$WORK/agent-$env/agent.yaml" <<EOF
name: demo-${env}
master: http://${MASTER_ADDR}
token_file: agent.token
serves:
  - { product: ${PRODUCT}, environment: ${env} }
paths:
  modules: ${WORK}/modules
  state: state
status_interval: 2s
secrets:
  provider: openbao
  params:
    addr: ${BAO_ADDR}
    token_file: ${WORK}/openbao/token
    mount: ${BAO_MOUNT}
EOF
		run_od agent validate -c "$WORK/agent-$env/agent.yaml"
		"$WORK/bin/onedeploy" agent -c "$WORK/agent-$env/agent.yaml" >"$WORK/agent-$env/agent.log" 2>&1 &
		pid=$!
		if [ "$env" = testing ]; then AGENT_TESTING_PID=$pid; else AGENT_PRODUCTION_PID=$pid; fi
		wait_for 30 "agent demo-$env to be online" agent_online "demo-$env"
	done
	run_od agents
}

stage_before_releases() {
	step "status before any release: automation waits, and says why"
	run_od status "$PRODUCT" testing
	expect_in "$OUT" "automation: waiting; no release of ${PRODUCT} has been accepted yet" "testing waits for a release"
	run_od status "$PRODUCT" production
	expect_in "$OUT" "automation: waiting; no release has been verified on testing yet" "production waits for testing"
	NOTES=$(notes_count)
}

# apply_production applies the ready plan of automation of the source on
# production, as a person does.
apply_production() {
	local source=$1 id
	wait_for 60 "a ready plan of $source on production" has_ready_plan production "$source"
	id=$(ready_plan production "$source")
	run_od plans "$PRODUCT" production
	expect_note "PLAN ${PRODUCT}/production" "apply: onedeploy apply $id"
	step "onedeploy apply $id --yes (production waits for a person: deploy approve)"
	run_od apply "$id" --yes
	expect_in "$OUT" "applied: ${PRODUCT}/production is at revision" "the deployment of production applied"
	expect_not_in "$OUT" "on hold" "applying the plan of automation sets no hold"
}

# testing_takes: automation plans and applies release n (of the version)
# on testing by itself.
testing_takes() {
	local n=$1 version=$2
	step "testing: automation plans and applies release $n by itself (deploy auto)"
	wait_status testing "\(release $n\), verified release $n +SYNCED" "testing is at release $n, verified, synced"
	grep -q ' automation' <<<"$(newest_deployment testing)" || die "the newest deployment of testing is not by automation"
	info "ok: the deployment of testing is by automation, no command of a person"
	expect_note "PLAN ${PRODUCT}/testing" "applying now"
	expect_note "APPLIED ${PRODUCT}/testing"
	expect_serving testing "$version" "$(sha_of "${SECRET_TESTING[${#SECRET_TESTING[@]} - 1]}")"
}

# release_to_both: release n of a version goes to testing by automation
# alone; production gets a ready plan that a person applies.
release_to_both() {
	local n=$1 version=$2
	testing_takes "$n" "$version"
	step "production: automation's plan of release $n waits for a person (deploy approve, after testing)"
	apply_production "release $n"
	wait_status production "\(release $n\).* +SYNCED" "production is at release $n, synced"
	expect_note "APPLIED ${PRODUCT}/production"
	expect_serving production "$version" "$(sha_of "${SECRET_PRODUCTION[1]}")"
	notes_since
}

# stage_approve: with release: approve the builder's images and its clean
# report make no release; a person looks with "release next" and makes it
# with "release create".
stage_approve() {
	step "the builder's run on commit $(short_of 1): the description and version 1 of the service, then a clean report"
	push_description 1 "$(commit_of 1)"
	push_app 1 "$(commit_of 1)"
	local from
	from=$(looks)
	report 1 built 1 built
	wait_looks "$from" 1
	run_od releases "$PRODUCT"
	expect_in "$OUT" "no releases" "release: approve: the master made no release by itself"

	step "onedeploy release next: what a release would be made of now"
	expect_next "ready: every build of $(short_of 1) is done" "the set is ready by the report"
	grep -Eq "^app +- +1  $(short_of 1) +new$" <<<"$OUT" || die "release next does not mark version 1 of app new:
$OUT"
	info "ok: the versions in the registry are new"
	expect_in "$OUT" "create it:  onedeploy release create ${PRODUCT}" "release next says how to make the release"

	step "onedeploy release create --yes: a person makes release 1"
	run_od release create "$PRODUCT" --yes
	expect_in "$OUT" "release 1 of ${PRODUCT} made" "release 1 is made"
	wait_release 1 'made by demo with "onedeploy release create"'

	release_to_both 1 1
	step "the plan of testing resolved the version of the secret"
	run_od state get "$PRODUCT" testing
	expect_in "$OUT" "${SECRET}: 1" "the state of testing names version 1 of $SECRET"
	version_files_are testing 1 || die "the files of $SECRET on demo-testing are \"$(version_files testing)\", expected \"1\""
	info "ok: demo-testing holds the file of version 1 only"
}

# reconnected: both agents registered with the master again after line
# from of their logs.
# shellcheck disable=SC2329,SC2317 # only passed by name to wait_for
reconnected() {
	has_line_after "$WORK/agent-testing/agent.log" "$1" 'msg="registered with the master"' &&
		has_line_after "$WORK/agent-production/agent.log" "$2" 'msg="registered with the master"'
}

# stage_restart_auto stops the master and starts it again on the same
# address with release: auto; the agents reconnect by themselves.
stage_restart_auto() {
	step "stop the master and start it again on $MASTER_ADDR with release: auto"
	local t p
	t=$(lines_of "$WORK/agent-testing/agent.log")
	p=$(lines_of "$WORK/agent-production/agent.log")
	stop_process "$MASTER_PID" master || die "the master did not stop"
	MASTER_PID=""
	write_server_yaml auto "$MASTER_ADDR"
	local from
	from=$(lines_of "$(master_log)")
	run_master
	wait_line_after 30 "the master to listen again" "$(master_log)" "$from" "msg=listening address=$MASTER_ADDR"
	info "the master listens on $MASTER_ADDR again"
	wait_for 60 "both agents to register with the master again" reconnected "$t" "$p"
	info "ok: both agents registered with the master again"
	run_od agents
	wait_status testing "\(release 1\), verified release 1 +SYNCED" "testing is still at release 1"
	notes_since
}

# release_by_report: the builder's run n pushes version n of the service and
# reports it clean; the master makes release n with no command.
release_by_report() {
	local n=$1
	step "the builder's run on commit $(short_of "$n"): version $n of the service, then a clean report"
	push_app "$n" "$(commit_of "$n")"
	report "$n" built "$n" built
	wait_release "$n" "made by automation from the report of $(short_of "$n")"
}

stage_rotate_secret() {
	step "write version 2 of the secret of testing: the secrets tick makes automation plan and apply"
	SECRET_TESTING+=("$(random_value)")
	bao_write testing "${SECRET_TESTING[2]}"
	wait_for 60 "testing to take version 2 of $SECRET" secret_version_is testing 2
	wait_status testing "\(release 2\).* +SYNCED" "testing is synced with version 2 of the secret"
	grep -q ' automation' <<<"$(newest_deployment testing)" || die "the newest deployment of testing is not by automation"
	info "ok: automation applied the new version by itself"
	expect_note "APPLIED ${PRODUCT}/testing" "  secrets: ${SECRET} 1 -> 2"
	expect_serving testing 2 "$(sha_of "${SECRET_TESTING[2]}")"
	wait_for 30 "the files of versions 1 and 2" version_files_are testing "1 2"
	info "ok: the files of versions 1 and 2 are kept (this release and the one before it, as docs/secrets.md says)"
	notes_since
}

stage_pin() {
	step "pin $SERVICE of production to version 1: automation's next plan keeps it"
	run_od pin "$PRODUCT" production "$SERVICE" 1
	wait_for 60 "a plan of production with the pin" has_ready_plan production "release 2"
	local id
	id=$(ready_plan production "release 2")
	run_od plans show "$id"
	expect_in "$OUT" "pinned to version 1" "the plan says the pin keeps $SERVICE at version 1"
	grep -Eq "^    ~ ${SERVICE} +2 \([0-9a-f]+\) -> 1 \([0-9a-f]+\)$" <<<"$OUT" ||
		die "the plan does not take $SERVICE from version 2 to version 1"
	info "ok: the plan takes $SERVICE from version 2 to version 1"
	notes_since
	step "unpin: production is at its target again; automation supersedes the plan of the pin"
	run_od unpin "$PRODUCT" production "$SERVICE"
	wait_for 30 "plan $id to be superseded" plan_status_is production "$id" superseded
	run_od plans "$PRODUCT" production
	info "ok: plan $id of the pin is superseded"
	run_od pins "$PRODUCT" production
}

# plan_status_is checks the status of a plan of env in the list of plans.
# shellcheck disable=SC2329,SC2317 # only passed by name to wait_for
plan_status_is() { od plans "$PRODUCT" "$1" | awk -v id="$2" -v st="$3" '$1 == id && $0 ~ (" " st " ") { found = 1 } END { exit !found }'; }

no_plan_of() { [ -z "$(od plans "$PRODUCT" "$1" | awk -v src="$2" '$0 ~ (" " src " ")')" ]; }

# held_pass_or_plan: production had a pass on hold after line $1 of the
# master's log, or got a plan of release 3 (which the check then reports).
# shellcheck disable=SC2329,SC2317 # only passed by name to wait_for
held_pass_or_plan() {
	has_line_after "$(master_log)" "$1" 'msg="automation: the environment is on hold"' "product=$PRODUCT" "environment=production" ||
		! no_plan_of production "release 3"
}

stage_hold() {
	step "hold production: automation leaves it alone"
	run_od hold "$PRODUCT" production --reason "the demo shows hold"
	local from
	from=$(lines_of "$(master_log)")
	release_by_report 3
	wait_status testing "\(release 3\), verified release 3 +SYNCED" "release 3 reached testing by automation"
	wait_line_after 30 "the master to log release 3 verified on testing" "$(master_log)" "$from" \
		'msg="automation: release verified"' "product=$PRODUCT" "environment=testing" "release=3"
	wait_for 30 "a pass of production after release 3 was verified on testing" held_pass_or_plan "$LINE"
	info "ok: production had a pass after release 3 was verified on testing (its line in the log, or a plan)"
	expect_serving testing 3 "$(sha_of "${SECRET_TESTING[2]}")"
	wait_for 30 "the files of version 2 only" version_files_are testing "2"
	info "ok: after the next release the file of version 1 is gone, as docs/secrets.md says"
	run_od status "$PRODUCT" production
	expect_in "$OUT" "HOLD (by demo: the demo shows hold)" "production is on hold"
	no_plan_of production "release 3" || die "production got a plan of release 3 while on hold"
	info "ok: production got no plan of release 3 while on hold: its pass logged \"the environment is on hold\""
	expect_serving production 2 "$(sha_of "${SECRET_PRODUCTION[1]}")"
	notes_since

	step "resume production --yes: automation builds the plan of release 3"
	run_od resume "$PRODUCT" production --yes
	apply_production "release 3"
	wait_status production "\(release 3\).* +SYNCED" "production is at release 3, synced"
	expect_serving production 3 "$(sha_of "${SECRET_PRODUCTION[1]}")"
	notes_since
}

# stage_modified: a version nobody reported, built from a modified tree. No
# build is recorded as not done, so after registry.wait the master makes
# the release of what the registry holds, and the mark shows everywhere.
stage_modified() {
	step "version 4 of the service, built from a modified tree, pushed by hand: no report follows"
	push_app 4 "$(commit_of 4)" true
	run_od release check "$PRODUCT"
	expect_next "waiting for the report of the build until" "the master waits for a report first"
	expect_in "$OUT" "$(short_of 4), modified tree" "release next marks the version built from a modified tree"
	wait_release 4 "made by automation from the versions in the registry"
	expect_in "$OUT" "modified tree" "release show marks the version"

	testing_takes 4 4
	local id
	id=$(plan_of testing "release 4")
	run_od plans show "$id"
	expect_in "$OUT" "-> 4 ($(short_of 4), modified tree)" "the plan of testing marks the version"
	run_od status "$PRODUCT" testing
	expect_in "$OUT" "modified tree" "status marks the version"
	run_od history "$PRODUCT" testing
	expect_in "$OUT" "modified tree" "history marks the version"
	expect_note "APPLIED ${PRODUCT}/testing" "${SERVICE}: 3 ($(short_of 3)) -> 4 ($(short_of 4), modified tree)"
	notes_since
}

# stage_not_done: a build not done holds automation, however long it
# waits; release create goes around it.
stage_not_done() {
	step "the builder's run on commit $(short_of 5): docs failed; then version 5 of the service"
	report 5 built 5 failed
	push_app 5 "$(commit_of 5)"
	local seen from
	expect_next "waiting: docs failed at $(short_of 5)" "release next says what holds the release"
	# The look of release next read version 5: the set has not changed
	# since then at the latest, and the rule of the registry could release
	# it only at a look that starts more than registry.wait after that.
	seen=$SECONDS
	run_od status "$PRODUCT" testing
	expect_in "$OUT" "${PRODUCT}: the registry holds versions newer than release 4: onedeploy release next ${PRODUCT}" "status hints at the new versions"
	while [ "$((SECONDS - seen))" -le "$WAIT" ]; do sleep 0.5; done
	info "more than registry.wait (${WAIT}s) passed since a look read version 5"
	# Two looks: the second starts when the first has acted.
	from=$(looks)
	wait_looks "$from" 2
	[ "$(releases_count)" = 4 ] || die "a release was made while docs is recorded as failed"
	info "ok: no release while docs is recorded as failed"

	step "onedeploy release create --yes: a person makes release 5 around the failed build"
	run_od release create "$PRODUCT" --yes
	expect_in "$OUT" "automation would not make this release: waiting: docs failed at $(short_of 5)" "release create says what it goes around"
	expect_in "$OUT" "release 5 of ${PRODUCT} made" "release 5 is made"
	testing_takes 5 5
	# Production gets its plan of release 5 a moment after the verification
	# on testing (its checks ask the agent about every unit); the next stage
	# counts the plans.
	wait_for 60 "a ready plan of release 5 on production" has_ready_plan production "release 5"
	info "ok: production has a ready plan of release 5"
	notes_since
}

# stage_refused: a pushed document that cannot be a release is refused,
# gets no number, is not stored and makes nothing.
stage_refused() {
	step "a pushed document that cannot be a release: refused, no number, nothing planned or notified"
	local plans_before notes_before from code=0
	plans_before=$(od plans "$PRODUCT" | wc -l)
	notes_before=$(notes_count)
	from=$(looks)
	pushed_doc 9 | sed 's/^format: 1$/format: 2/' >"$WORK/refused.yaml"
	OUT=$(od release push -f "$WORK/refused.yaml" 2>&1) || code=$?
	show "$OUT"
	[ "$code" = 1 ] || die "release push of an invalid document exited $code, expected 1"
	expect_in "$OUT" "release of ${PRODUCT} refused: " "the master refused the document"
	run_od releases "$PRODUCT"
	[ "$(releases_count)" = 5 ] || die "the refused document got a number"
	info "ok: the refused document got no number"
	# A stored document would have made automation plan at once, and the
	# next look would have released the registry's set over it: wait for
	# two looks (the second starts when the first has acted) before saying
	# nothing happened.
	wait_looks "$from" 2
	[ "$(releases_count)" = 5 ] || die "a release was made after the refused document"
	[ "$(od plans "$PRODUCT" | wc -l)" = "$plans_before" ] || die "a plan was made after the refused document"
	info "ok: nothing was planned"
	[ "$(notes_count)" = "$notes_before" ] || die "a notification was sent for the refused document"
	info "ok: nothing was notified"
}

# pushed_doc writes a release document of version n of the service, as a
# person writes one for "release push", with a commit no run of the
# builder has.
pushed_doc() {
	local version=$1 commit
	commit=$(commit_of "by-hand-$version")
	printf 'format: 1\nproduct: %s\nrevision: %s\nsubject: "demo version %s, written by hand"\ncreated: %s\nspec:\n' \
		"$PRODUCT" "$commit" "$version" "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
	product_file | sed 's/^/  /'
	printf 'artifacts:\n  %s: { version: "%s", revision: %s }\n' "$IMAGE" "$version" "$commit"
}

# failed_pass_or_note: testing had a pass after line $1 of the master's log
# that found the failure it had told already, or plan-failed was told
# again (which the check then reports).
# shellcheck disable=SC2329,SC2317 # only passed by name to wait_for
failed_pass_or_note() {
	has_line_after "$(master_log)" "$1" 'msg="automation: the plan of the target failed its checks before' \
		"product=$PRODUCT" "environment=testing" ||
		[ "$(count_notes "PLAN FAILED ${PRODUCT}/testing")" -gt 1 ]
}

# stage_missing_image: a release pushed by hand names version 9, which is
# never built. docs is still recorded as failed, so automation makes no
# release of the registry's set meanwhile.
stage_missing_image() {
	step "a release whose image does not exist (pushed by hand): the plan fails its checks, the environments keep serving"
	pushed_doc 9 >"$WORK/release-9.yaml"
	run_od release push -f "$WORK/release-9.yaml"
	expect_in "$OUT" "release 6 of ${PRODUCT} accepted" "the master took release 6"
	expect_note "PLAN FAILED ${PRODUCT}/testing"
	run_od status "$PRODUCT" testing
	expect_in "$OUT" "automation: plan-failed: the plan of release 6 failed its checks" "status says the plan failed"
	step "two more passes of testing (a pin and an unpin of a service no release has): plan-failed is not told again"
	local args from
	for args in "pin $PRODUCT testing absent 1" "unpin $PRODUCT testing absent"; do
		from=$(lines_of "$(master_log)")
		# shellcheck disable=SC2086 # the words of the command
		run_od $args
		wait_for 30 "a pass of testing after: $args" failed_pass_or_note "$from"
	done
	info "ok: testing had two passes after the pin and the unpin (their lines in the log, or a new notification)"
	step "two more looks at the registry: its set differs from release 6, but docs is recorded as failed"
	from=$(looks)
	wait_looks "$from" 2
	[ "$(releases_count)" = 6 ] || die "a release was made while docs is recorded as failed"
	info "ok: no release of the registry's set"
	[ "$(count_notes "PLAN FAILED ${PRODUCT}/testing")" = 1 ] || die "plan-failed was notified $(count_notes "PLAN FAILED ${PRODUCT}/testing") times"
	info "ok: plan-failed was notified once"
	expect_serving testing 5 "$(sha_of "${SECRET_TESTING[2]}")"
	expect_serving production 3 "$(sha_of "${SECRET_PRODUCTION[1]}")"
	notes_since
}

# stage_clean_report: a clean complete report makes the next release of
# what the registry holds; testing is in sync again.
stage_clean_report() {
	step "the builder's run on commit $(short_of 7): docs is built again, web is skipped (a clean report)"
	report 7 skipped 5 built
	wait_release 7 "made by automation from the report of $(short_of 7)"
	wait_status testing "verified release 7 +SYNCED" "release 7 is verified on testing, synced"
	expect_in "$OUT" "automation: applied: release 7 changes nothing here" "release 7 changes nothing on testing: version 5 of release 5 runs"
	expect_serving testing 5 "$(sha_of "${SECRET_TESTING[2]}")"
	notes_since
}

# stage_bad_description: a description that cannot be used is notified
# once and makes no release; a good one under a new version does.
stage_bad_description() {
	step "a description whose product file lacks the artifact of $SERVICE: no release, notified once"
	local before from
	before=$(releases_count)
	push_description 2 "$(commit_of 8)" broken
	expect_note "RELEASE FAILED ${PRODUCT}"
	from=$(looks)
	wait_looks "$from" 3
	[ "$(count_notes "RELEASE FAILED ${PRODUCT}")" = 1 ] || die "release-failed was notified $(count_notes "RELEASE FAILED ${PRODUCT}") times"
	info "ok: release-failed was notified once over three looks"
	[ "$(releases_count)" = "$before" ] || die "a release was made of a description that cannot be used"
	info "ok: the number of releases is unchanged"
	expect_next "cannot be made: description:" "release next says why no release can be made"
	notes_since

	step "the builder's run on commit $(short_of 9): a good description as version 3, then a clean report"
	push_description 3 "$(commit_of 9)"
	report 9 skipped 5 built
	wait_release 8 "made by automation from the report of $(short_of 9)"
	wait_status testing "verified release 8 +SYNCED" "release 8 is verified on testing, synced"
	notes_since
}

stage_rollback() {
	step "rollback ${PRODUCT} testing --yes: back to the previous revision, and on hold"
	run_od rollback "$PRODUCT" testing --yes
	expect_in "$OUT" "applied: ${PRODUCT}/testing is at revision" "the rollback applied"
	wait_status testing "SYNCED +HOLD" "testing is synced and on hold"
	expect_in "$OUT" "HOLD (by demo: " "status says who put testing on hold and why"
	expect_in "$OUT" "automation: off (hold)" "status says automation is off"
	expect_serving testing 4 "$(sha_of "${SECRET_TESTING[2]}")"
	step "$STATIC is at version 4 again; version 5, rolled back from, keeps running beside it"
	expect_slots testing "4 5"
	notes_since
}

# stage_slots_first: release 1 runs static in the slot of version 1.
stage_slots_first() {
	step "$STATIC (keep_versions: 1): release 1 runs in a slot of its own"
	expect_slots testing "1"
}

# stage_slots_second: release 2 runs static in a second slot; the container
# of version 1 is the one it was.
stage_slots_second() {
	step "$STATIC: release 2 runs beside version 1, which is left as it was"
	local before=${SLOT_ID[testing/1]}
	expect_slots testing "2 1"
	[ "${SLOT_ID[testing/1]}" = "$before" ] || die "the container of version 1 of $STATIC was replaced by release 2"
	info "ok: the container of version 1 is the one it was (${before:0:12})"
	run_od status "$PRODUCT" testing
	expect_in "$OUT" "${STATIC}@2" "status shows the slot of version 2"
	expect_in "$OUT" "${STATIC}@1" "status shows the slot of version 1"
}

# stage_slots_third: release 3 keeps version 2; the slot of version 1 is
# removed.
stage_slots_third() {
	step "$STATIC: release 3 keeps version 2; the slot of version 1 is removed"
	expect_slots testing "3 2"
}

stage_end() {
	local env
	for env in testing production; do
		step "onedeploy history ${PRODUCT} $env"
		run_od history "$PRODUCT" "$env"
		step "onedeploy deployments ${PRODUCT} $env"
		run_od deployments "$PRODUCT" "$env"
		step "onedeploy status ${PRODUCT} $env"
		run_od status "$PRODUCT" "$env"
	done
	step "onedeploy releases ${PRODUCT}"
	run_od releases "$PRODUCT"
	step "onedeploy audit"
	run_od audit
	step "the notifications sent (titles, as onenotify got them)"
	local f
	while IFS= read -r -d '' f; do
		info "$(title_of "$f")"
	done < <(find "$WORK/notify/calls" -type f -print0 | sort -z)
}

# stage_tokens checks, in the stand-in's log, that the master's token read
# metadata only and that every read of a value carried the agents' token.
stage_tokens() {
	if [ -z "$BAO_PID" ]; then
		info "OpenBao's dev server has one root token, which the master and the agents share here"
		return
	fi
	step "the secrets provider's log: the master's token read metadata only, the agents' token every value"
	local log="$WORK/openbao/openbao.log" values metadata wrong
	values=$(grep -cE ' GET "/v1/kv/data/[^"]*" 200 token=full$' "$log" || true)
	metadata=$(grep -cE ' GET "/v1/kv/metadata/[^"]*" 200 token=metadata$' "$log" || true)
	wrong=$(grep -E ' token=(metadata|none)$' "$log" | grep -cvE ' GET "/v1/kv/metadata/[^"]*" [0-9]+ token=metadata$' || true)
	[ "$values" -gt 0 ] || die "no value was read with the agents' token"
	[ "$metadata" -gt 0 ] || die "the master's token read no metadata"
	[ "$wrong" = 0 ] || die "$wrong requests carried the master's token outside the metadata, or no token"
	info "ok: $values reads of a value, all with the agents' token; $metadata reads of metadata with the master's; nothing else with it"
}

# stage_no_value_anywhere searches the logs of the master, the agents, the
# registry and the stand-in, the notifications, the master's database, the
# agents' files (but the secret files and their own token files) and the
# demo's own output for the values of the secrets and for the tokens: the
# publisher's, the user's and the agents'. The values are given to grep in
# a file, never on its command line.
stage_no_value_anywhere() {
	step "no log, notification or output holds a value of the secret or a token"
	local patterns="$WORK/patterns" v found
	: >"$patterns"
	chmod 600 "$patterns"
	for v in "${SECRET_TESTING[@]:1}" "${SECRET_PRODUCTION[@]:1}"; do
		printf '%s\n' "$v" >>"$patterns"
	done
	cat "$WORK/builder/report.token" "$WORK/agent-testing/agent.token" "$WORK/agent-production/agent.token" >>"$patterns"
	printf '%s\n' "$USER_TOKEN" >>"$patterns"
	grep -rqF -f "$patterns" "$(secrets_dir_of testing)" || die "the search does not find the values in their own files"
	grep -qF -f "$patterns" "$WORK/builder/header" || die "the search does not find the publisher token in the builder's header file"
	grep -qF -f "$patterns" "$WORK/agent-production/agent.token" || die "the search does not find the agent's token in its file"
	info "ok: the search finds the values in the agent's secret files and the tokens in the builder's and the agent's files (it works)"
	found=$(grep -rlF -f "$patterns" --exclude-dir='*.secrets' --exclude='agent.token' \
		"$WORK/master" "$WORK/agent-testing" "$WORK/agent-production" "$WORK/registry/registry.log" \
		"$WORK/notify" "$WORK/output.log" "$WORK/openbao/openbao.log" 2>/dev/null || true)
	[ -z "$found" ] || die "a value of the secret or a token is in: $found"
	info "ok: no value and no token (the publisher's, the user's, the agents') in the logs of the master, the agents, the registry and the provider, the notifications, the database or the demo's output"
	rm -f "$patterns"
}

# --- the demo ----------------------------------------------------------------

check_tools

step "remove what an earlier run left (only ${PREFIX}*)"
remove_docker_objects

WORK=$(mktemp -d "${TMPDIR:-/tmp}/onedeploy-demo.XXXXXX")
info "work directory: $WORK"
export XDG_CONFIG_HOME="$WORK/xdg" # no client.yaml of the person running the demo

build_all
start_registry
start_openbao
write_first_secrets
start_master
start_agents
stage_before_releases
stage_approve
stage_slots_first
stage_restart_auto
release_by_report 2
release_to_both 2 2
stage_slots_second
stage_rotate_secret
stage_pin
stage_hold
stage_slots_third
stage_modified
stage_not_done
stage_refused
stage_missing_image
stage_clean_report
stage_bad_description
stage_rollback
stage_end
stage_tokens
stage_no_value_anywhere
