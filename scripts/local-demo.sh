#!/usr/bin/env bash
# The local demo (make demo): a master, one agent and the docker module on
# the docker of this machine. It builds onedeploy, starts the test registry
# (internal/testmods/registry, a process of the demo on loopback), builds
# and pushes two versions of a small service, then pushes releases, plans,
# applies and rolls back through the client commands, checking each step.
#
# The machine may run other containers: every docker object the demo makes
# is named onedeploy-demo* (the product is onedeploy-demo), and it removes
# only those, by exact name or an anchored name filter, never with a prune.
# No image has to be present and nothing is pulled: the service is built on
# busybox:1.37 when that image is present, else on onedeploy-demo-base:local,
# built FROM scratch from the host's static busybox. Everything else lives
# in one temporary directory, removed on exit.
set -euo pipefail

PREFIX=onedeploy-demo
PRODUCT=onedeploy-demo
ENVIRONMENT=testing
# The registry:2 container and its volume of earlier versions of the demo:
# removed when an earlier run left them.
OLD_REGISTRY_VOLUME=onedeploy-demo-registry
PROJECT=${PRODUCT}_${ENVIRONMENT}_web # the compose project of the docker module
BUSYBOX_IMAGE=busybox:1.37             # the base when it is present; never removed
BUILT_BASE=onedeploy-demo-base:local   # else this, built from the host's busybox
NO_BASE="nothing is pulled: make the image $BUSYBOX_IMAGE present, or install a statically linked busybox (Debian and Ubuntu: busybox-static) in PATH to build $BUILT_BASE from"
ROOT=$(cd "$(dirname "$0")/.." && pwd)

WORK=""
MASTER_PID=""
AGENT_PID=""
REGISTRY_PID=""
IMAGE=""
BASE=""         # the image the service is built on
HOST_BUSYBOX="" # the busybox BUILT_BASE is built from

step() { printf '\n==> %s\n' "$*"; }
info() { printf '    %s\n' "$*"; }
die() {
	printf '\nlocal-demo: FAILED: %s\n' "$*" >&2
	exit 1
}

# --- docker objects, all named onedeploy-demo* ---------------------------

remove_containers() {
	local c
	for c in $(docker ps -a --filter "name=^${PREFIX}" --format '{{.Names}}' | grep -E "^${PREFIX}" || true); do
		info "remove container $c"
		docker rm -f "$c" >/dev/null || true
	done
}

remove_networks() {
	local n
	for n in $(docker network ls --filter "name=^${PREFIX}" --format '{{.Name}}' | grep -E "^${PREFIX}" || true); do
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

# remove_images removes the images of the demo by their exact tags: those
# of this run, and those of an earlier run (another registry port); then
# the base the demo built.
remove_images() {
	local tag
	for tag in $(docker image ls --format '{{.Repository}}:{{.Tag}}' |
		grep -E "^127\.0\.0\.1:[0-9]+/${PREFIX}/app:[0-9]+$" || true); do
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
# the demo's onedeploy or test registry, so that a signal never reaches a
# process that took over a reused pid.
own_child() {
	local pid=$1 ppid args
	ppid=$(ps -o ppid= -p "$pid" 2>/dev/null | tr -d ' ') || return 1
	args=$(ps -o args= -p "$pid" 2>/dev/null) || return 1
	[ "$ppid" = "$$" ] && case "$args" in "$WORK/bin/onedeploy "* | "$WORK/bin/onedeploy-test-registry "*) true ;; *) false ;; esac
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
	docker ps -a --filter "name=^${PREFIX}" --format 'container {{.Names}}' | grep -E "^container ${PREFIX}"
	docker network ls --filter "name=^${PREFIX}" --format 'network {{.Name}}' | grep -E "^network ${PREFIX}"
	if docker volume inspect "$OLD_REGISTRY_VOLUME" >/dev/null 2>&1; then
		echo "volume $OLD_REGISTRY_VOLUME"
	fi
	docker image ls --format 'image {{.Repository}}:{{.Tag}}' | grep -E "^image 127\.0\.0\.1:[0-9]+/${PREFIX}/app:[0-9]+$"
	if docker image inspect "$BUILT_BASE" >/dev/null 2>&1; then
		echo "image $BUILT_BASE"
	fi
	true
}

cleanup() {
	local code=$?
	set +e
	# A second Ctrl-C must not stop the clean-up half way.
	trap - EXIT
	trap '' INT TERM
	step "clean up"
	stop_process "$AGENT_PID" agent || code=1
	stop_process "$MASTER_PID" master || code=1
	stop_process "$REGISTRY_PID" registry || code=1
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

# wait_for runs a command until it succeeds, for at most $1 seconds.
wait_for() {
	local seconds=$1 what=$2
	shift 2
	local end=$((SECONDS + seconds))
	until "$@" >/dev/null 2>&1; do
		if [ "$SECONDS" -ge "$end" ]; then
			die "timed out after ${seconds}s waiting for $what"
		fi
		sleep 0.2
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

plan_id() { sed -n 's/^plan \([0-9][0-9]*\) .*/\1/p' | head -n 1; }

# expect_serving checks that the containers of the service that run are
# exactly two, of the image of the version, and answer the version over
# HTTP.
expect_serving() {
	local version=$1 c image answer n=0
	for c in $(docker ps --filter "label=com.docker.compose.project=${PROJECT}" --format '{{.Names}}'); do
		case "$c" in "${PREFIX}"*) ;; *) die "container $c of the project is not named ${PREFIX}*" ;; esac
		image=$(docker inspect -f '{{.Config.Image}}' "$c")
		answer=$(docker exec "$c" wget -qO- http://127.0.0.1:3000/ 2>/dev/null || true)
		info "$c: image $image, answers \"$answer\""
		[ "$image" = "$IMAGE:$version" ] || die "$c runs $image, expected $IMAGE:$version"
		[ "$answer" = "$version" ] || die "$c answers \"$answer\", expected \"$version\""
		n=$((n + 1))
	done
	[ "$n" -eq 2 ] || die "$n containers serve, expected 2"
	info "ok: 2 containers serve version $version"
}

# release_doc writes the release of a version to stdout.
release_doc() {
	local version=$1 commit=$2
	cat <<EOF
format: 1
product: ${PRODUCT}
revision: ${commit}
subject: "demo version ${version}"
created: $(date -u +%Y-%m-%dT%H:%M:%SZ)
spec:
  product: ${PRODUCT}
  services:
    web:
      module: docker
      params:
        port: 3000
        replicas: 2
        healthcheck:
          test: ["CMD", "wget", "-qO-", "http://127.0.0.1:3000/"]
          interval: 1s
          timeout: 1s
          retries: 1
          start_period: 15s
        stop_grace: 2s
        drain: { wait: 1s }
        rollout: { strategy: rolling, timeout: 60s, settle: 1s }
      environments:
        ${ENVIRONMENT}: {}
artifacts:
  web: { module: docker, ref: ${IMAGE}, version: "${version}", revision: ${commit} }
EOF
}

# deploy plans the latest release, applies it and checks the result.
deploy() {
	local what=$1 want_revision=$2 out id
	step "plan ${PRODUCT} ${ENVIRONMENT} ($what)"
	out=$(od plan "$PRODUCT" "$ENVIRONMENT" --release latest) || die "plan failed:
$out"
	printf '%s\n' "$out"
	id=$(printf '%s\n' "$out" | plan_id)
	[ -n "$id" ] || die "no plan id in the output of plan"
	expect_in "$out" "READY" "the plan is ready"
	step "apply $id --yes"
	out=$(od apply "$id" --yes 2>&1) || die "apply failed:
$out"
	printf '%s\n' "$out"
	expect_in "$out" "applied: ${PRODUCT}/${ENVIRONMENT} is at revision ${want_revision}" "the deployment applied"
}

# expect_synced waits until status says synced. The status is what the
# agent reported last; it reports right after every task it ran, so the
# report of the release may come a moment after the apply ended.
expect_synced() {
	local out end=$((SECONDS + 30))
	step "onedeploy status ${PRODUCT} ${ENVIRONMENT}"
	until out=$(od status "$PRODUCT" "$ENVIRONMENT") && [[ $out == *SYNCED* ]]; do
		[ "$SECONDS" -lt "$end" ] || die "the environment is not synced after 30s:
$out"
		sleep 0.5
	done
	printf '%s\n' "$out"
	info "ok: the environment is synced"
}

show_containers() {
	step "docker ps --filter name=^${PREFIX}"
	docker ps --filter "name=^${PREFIX}" --format 'table {{.Names}}\t{{.Image}}\t{{.Status}}'
}

# --- the demo ----------------------------------------------------------------

step "check the tools, docker and the base image"
for tool in go docker curl sha1sum pgrep ps; do
	command -v "$tool" >/dev/null 2>&1 || die "$tool is not installed; the demo needs go, docker, curl, sha1sum, pgrep and ps"
done
docker compose version >/dev/null 2>&1 || die "the docker compose plugin is missing (docker compose version)"
docker info >/dev/null 2>&1 || die "docker does not answer (docker info)"
if docker image inspect "$BUSYBOX_IMAGE" >/dev/null 2>&1; then
	BASE=$BUSYBOX_IMAGE
	info "base image: $BASE"
elif HOST_BUSYBOX=$(command -v busybox); then
	info "$BUSYBOX_IMAGE is not present: the base image $BUILT_BASE is built from $HOST_BUSYBOX"
else
	die "no base image: $BUSYBOX_IMAGE is not present and there is no busybox in PATH; $NO_BASE"
fi

step "remove what an earlier run left (only ${PREFIX}*)"
remove_docker_objects

WORK=$(mktemp -d "${TMPDIR:-/tmp}/onedeploy-demo.XXXXXX")
info "work directory: $WORK"
export XDG_CONFIG_HOME="$WORK/xdg" # no client.yaml of the person running the demo

step "build onedeploy, the docker module and the test registry"
mkdir -p "$WORK/bin" "$WORK/modules"
(cd "$ROOT" && CGO_ENABLED=0 go build -o "$WORK/bin/onedeploy" ./cmd/onedeploy)
(cd "$ROOT" && CGO_ENABLED=0 go build -o "$WORK/modules/onedeploy-docker" ./cmd/onedeploy-docker)
(cd "$ROOT" && CGO_ENABLED=0 go build -o "$WORK/bin/onedeploy-test-registry" ./internal/testmods/registry)
od version

if [ -z "$BASE" ]; then
	step "build the base image $BUILT_BASE FROM scratch from $HOST_BUSYBOX"
	mkdir -p "$WORK/base"
	cp "$HOST_BUSYBOX" "$WORK/base/busybox"
	docker build -q --pull=false -f "$ROOT/cmd/onedeploy-docker/testdata/base/Dockerfile" \
		-t "$BUILT_BASE" "$WORK/base" >/dev/null
	docker run --rm --pull=never "$BUILT_BASE" /bin/busybox true ||
		die "$HOST_BUSYBOX does not run in an image FROM scratch: it must be statically linked; $NO_BASE"
	BASE=$BUILT_BASE
	busybox_version=$("$HOST_BUSYBOX" 2>/dev/null | head -n 1 || true)
	info "base image: built from $HOST_BUSYBOX ($busybox_version)"
fi

step "start the test registry on a free loopback port"
mkdir -p "$WORK/registry"
# Started directly: $! must be the pid of the registry itself.
"$WORK/bin/onedeploy-test-registry" --listen 127.0.0.1:0 --dir "$WORK/registry/data" \
	--addr-file "$WORK/registry/addr" 2>"$WORK/registry/registry.log" &
REGISTRY_PID=$!
wait_for 30 "the registry to listen" test -s "$WORK/registry/addr"
REGISTRY_ADDR=$(head -n 1 "$WORK/registry/addr")
case "$REGISTRY_ADDR" in 127.0.0.1:*) ;; *) die "the registry listens on \"$REGISTRY_ADDR\", not on 127.0.0.1" ;; esac
info "registry: $REGISTRY_ADDR (log: $WORK/registry/registry.log)"
wait_for 30 "the registry" curl -sf "http://$REGISTRY_ADDR/v2/"
IMAGE="$REGISTRY_ADDR/${PREFIX}/app"

# The commits of the two versions, as onebuilder would give them.
COMMIT1=$(printf 'onedeploy demo version 1' | sha1sum | cut -c1-40)
COMMIT2=$(printf 'onedeploy demo version 2' | sha1sum | cut -c1-40)
for v in 1 2; do
	commit=$COMMIT1
	[ "$v" = 2 ] && commit=$COMMIT2
	step "build and push $IMAGE:$v"
	docker build -q --pull=false --target app --build-arg "BASE=$BASE" --build-arg "VERSION=$v" --build-arg "REVISION=$commit" \
		-t "$IMAGE:$v" "$ROOT/cmd/onedeploy-docker/testdata/e2e" >/dev/null
	docker push -q "$IMAGE:$v" >/dev/null
	info "pushed $IMAGE:$v"
done

step "write server.yaml (tls: off, listen on a free loopback port)"
mkdir -p "$WORK/master"
cat >"$WORK/master/server.yaml" <<EOF
listen: 127.0.0.1:0
tls: off
paths:
  data: data
log:
  level: info
agent_timeout: 30s
products:
  ${PRODUCT}:
    environments:
      ${ENVIRONMENT}: { deploy: approve }
EOF
od server validate -c "$WORK/master/server.yaml"

step "create the tokens: a user, a publisher and the agent"
USER_TOKEN=$(od server token create -c "$WORK/master/server.yaml" --kind user --name demo 2>/dev/null)
PUBLISHER_TOKEN=$(od server token create -c "$WORK/master/server.yaml" --kind publisher --name "$PRODUCT" 2>/dev/null)
mkdir -p "$WORK/agent"
od server token create -c "$WORK/master/server.yaml" --kind agent --name demo-host \
	--serve "$PRODUCT/$ENVIRONMENT" >"$WORK/agent/agent.token" 2>/dev/null
chmod 600 "$WORK/agent/agent.token"
od server token list -c "$WORK/master/server.yaml"

step "start onedeploy server"
# Started directly, not through od: $! must be the pid of onedeploy itself.
"$WORK/bin/onedeploy" server -c "$WORK/master/server.yaml" >"$WORK/master/server.log" 2>&1 &
MASTER_PID=$!
wait_for 30 "the master to listen" grep -q 'msg=listening address=' "$WORK/master/server.log"
MASTER_ADDR=$(sed -n 's/.*msg=listening address=\([^ ]*\).*/\1/p' "$WORK/master/server.log" | head -n 1)
case "$MASTER_ADDR" in 127.0.0.1:*) ;; *) die "the master listens on \"$MASTER_ADDR\", not on 127.0.0.1" ;; esac
info "the master listens on $MASTER_ADDR (log: $WORK/master/server.log)"
export ONEDEPLOY_SERVER="http://$MASTER_ADDR" ONEDEPLOY_TOKEN="$USER_TOKEN"

step "start onedeploy agent demo-host with the docker module"
cat >"$WORK/agent/agent.yaml" <<EOF
name: demo-host
master: http://${MASTER_ADDR}
token_file: agent.token
serves:
  - { product: ${PRODUCT}, environment: ${ENVIRONMENT} }
paths:
  modules: ${WORK}/modules
  state: state
status_interval: 2s
EOF
od agent validate -c "$WORK/agent/agent.yaml"
"$WORK/bin/onedeploy" agent -c "$WORK/agent/agent.yaml" >"$WORK/agent/agent.log" 2>&1 &
AGENT_PID=$!
agent_online() { od agents | grep -Eq '^demo-host +online'; }
wait_for 30 "the agent to be online" agent_online
od agents

# The demo plans and applies by hand: hold keeps the master's automation
# from building plans of its own for the releases pushed below.
step "onedeploy hold ${PRODUCT} ${ENVIRONMENT}"
od hold "$PRODUCT" "$ENVIRONMENT" --reason "the demo plans by hand" || die "hold failed"

step "push release 1 (version 1)"
release_doc 1 "$COMMIT1" >"$WORK/release-1.yaml"
out=$(od --token "$PUBLISHER_TOKEN" release push -f "$WORK/release-1.yaml")
printf '%s\n' "$out"
expect_in "$out" "release 1 of ${PRODUCT} accepted" "release 1 is accepted"

deploy "release 1" 1
expect_synced
show_containers
expect_serving 1

step "push release 2 (version 2)"
release_doc 2 "$COMMIT2" >"$WORK/release-2.yaml"
out=$(od --token "$PUBLISHER_TOKEN" release push -f "$WORK/release-2.yaml")
printf '%s\n' "$out"
expect_in "$out" "release 2 of ${PRODUCT} accepted" "release 2 is accepted"

deploy "release 2" 2
expect_synced
show_containers
expect_serving 2

step "rollback ${PRODUCT} ${ENVIRONMENT} --yes"
out=$(od rollback "$PRODUCT" "$ENVIRONMENT" --yes 2>&1) || die "rollback failed:
$out"
printf '%s\n' "$out"
expect_in "$out" "(rollback to 1, from revision 2)" "the rollback goes to revision 1"
expect_in "$out" "applied: ${PRODUCT}/${ENVIRONMENT} is at revision 3" "the rollback applied"
expect_synced
show_containers
expect_serving 1

step "onedeploy history ${PRODUCT} ${ENVIRONMENT}"
out=$(od history "$PRODUCT" "$ENVIRONMENT")
printf '%s\n' "$out"
n=$(printf '%s\n' "$out" | grep -Ec '^revision [0-9]+ ' || true)
[ "$n" -eq 3 ] || die "history shows $n revisions, expected 3"
info "ok: history shows 3 revisions"
expect_in "$out" "rollback to 1  by demo" "revision 3 is the rollback"

step "onedeploy deployments"
od deployments "$PRODUCT" "$ENVIRONMENT"

step "onedeploy audit"
od audit

step "onedeploy agent history (the journal of demo-host)"
od agent history -c "$WORK/agent/agent.yaml"
