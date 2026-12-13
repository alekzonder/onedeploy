#!/bin/sh
# A docker CLI for tests. Its answers are real outputs of docker 29 with
# buildx 0.38 and compose 5.6. $FAKE_DOCKER_DIR holds its world:
#   calls.log           every command line it was called with
#   remote/<ref>        the tag exists in the registry ("/" and ":" as "_")
#   containers          the compose project shop_prod_api has two containers
#   images              the output of "docker image ls"
#   used-images         image IDs from docker container inspect
# and knobs, files whose presence changes its behaviour:
#   no-buildx           "docker buildx" is not installed
#   registry-denied     the registry refuses to answer: the login expired
#   registry-down       nothing that needs the registry works
#   fail-<command>      the command fails (fail-stop, fail-compose, ...)
#   network-<name>      the network exists
#   compose-version     what "docker compose version --short" prints (5.6.1)
# "docker pgid" is not docker's: it prints the process group of the fake.
D="$FAKE_DOCKER_DIR"
mkdir -p "$D/remote"
echo "$*" >> "$D/calls.log"

enc() { printf '%s' "$1" | tr '/:' '__'; }
host() { printf '%s' "${1%%/*}"; }
path() { r="${1#*/}"; printf '%s' "${r%:*}"; }
tag() { printf '%s' "${1##*:}"; }
down() {
  [ -e "$D/registry-down" ] || return 0
  if [ "$2" = pull ]; then
    echo "Error response from daemon: failed to resolve reference \"$1\": failed to do request: Head \"https://$(host "$1")/v2/$(path "$1")/manifests/$(tag "$1")\": dial tcp $(host "$1"): connect: connection refused" >&2
  else
    echo "ERROR: failed to do request: Head \"http://$(host "$1")/v2/$(path "$1")/manifests/$(tag "$1")\": dial tcp $(host "$1"): connect: connection refused" >&2
  fi
  exit 1
}
denied() {
  [ -e "$D/registry-denied" ] || return 0
  if [ "$2" = pull ]; then
    echo "Error response from daemon: pull access denied for ${1%:*}, repository does not exist or may require 'docker login': denied: requested access to the resource is denied" >&2
  else
    echo "ERROR: $1: failed to resolve source metadata: pull access denied, repository does not exist or may require authorization: server message: insufficient_scope: authorization failed" >&2
  fi
  exit 1
}
fail() {
  [ -e "$D/fail-$1" ] || return 0
  echo "Error response from daemon: $1 failed in the fake" >&2
  exit 1
}

case "$1" in
ps)
  fail ps
  case "$*" in
  *"--no-trunc"*) if [ -e "$D/used-images" ]; then awk '{print NR}' "$D/used-images"; fi ;;
  *) if [ -e "$D/containers" ]; then printf '6aa378993c87\n2aa43c6948e2\n'; fi ;;
  esac
  ;;
container)
  fail container
  cat "$D/used-images"
  ;;
inspect)
  cat <<'EOF'
[
    {
        "Image": "sha256:18875a159d1065129e5fc13fc9057ced44987a49702813fa6ad9cf6eafedef07",
        "Id": "6aa378993c8747ff88dc114885e0151cf0183dc826d3e244c55a6e2b6aa926e8",
        "Created": "2026-12-03T03:56:42.329137159Z",
        "Name": "/shop_prod_api-app-1",
        "RestartCount": 2,
        "State": {
            "Status": "running",
            "Running": true,
            "Paused": false,
            "Restarting": false,
            "OOMKilled": false,
            "Dead": false,
            "Pid": 1413103,
            "ExitCode": 0,
            "Error": "",
            "StartedAt": "2026-12-03T03:56:42.480193699Z",
            "FinishedAt": "0001-01-01T00:00:00Z",
            "Health": {
                "Status": "healthy",
                "FailingStreak": 0,
                "Log": [
                    {
                        "Start": "2026-12-03T03:56:43.753316508Z",
                        "End": "2026-12-03T03:56:43.841884859Z",
                        "ExitCode": 0,
                        "Output": ""
                    }
                ]
            }
        },
        "Config": {
            "Image": "registry.example.com/shop/api:14",
            "Labels": {
                "com.docker.compose.config-hash": "7722d0dfb8e86d576fc99b8522bbe6f6d503ffd90772ab601bd774d7fb27835f",
                "com.docker.compose.container-number": "1",
                "com.docker.compose.depends_on": "",
                "com.docker.compose.image": "sha256:66a6306db78bf2dbf3487f293aa8d6990d8e506fdffab9cc43fe422becf886e4",
                "com.docker.compose.oneoff": "False",
                "com.docker.compose.project": "shop_prod_api",
                "com.docker.compose.project.config_files": "/var/lib/onedeploy/shop/prod/api/compose.yaml",
                "com.docker.compose.project.working_dir": "/var/lib/onedeploy/shop/prod/api",
                "com.docker.compose.service": "app",
                "com.docker.compose.version": "5.6.1",
                "io.onedeploy.config-hash": "0123456789abcdef",
                "io.onedeploy.revision": "9f8e7d6c",
                "io.onedeploy.version": "14"
            }
        }
    },
    {
        "Id": "2aa43c6948e2a2bbd4c9db630a85374d7279748440e979950c439834527cb51f",
        "Created": "2026-12-03T03:50:12.32862609Z",
        "Name": "/shop_prod_api-app-2",
        "RestartCount": 0,
        "State": {
            "Status": "exited",
            "Running": false,
            "Paused": false,
            "Restarting": false,
            "OOMKilled": false,
            "Dead": false,
            "Pid": 0,
            "ExitCode": 137,
            "Error": "",
            "StartedAt": "2026-12-03T03:50:12.775389995Z",
            "FinishedAt": "2026-12-03T03:55:01.100000000Z"
        },
        "Config": {
            "Image": "registry.example.com/shop/api:13",
            "Labels": {
                "com.docker.compose.container-number": "2",
                "com.docker.compose.project": "shop_prod_api",
                "com.docker.compose.service": "app",
                "io.onedeploy.config-hash": "fedcba9876543210",
                "io.onedeploy.revision": "1a2b3c4d",
                "io.onedeploy.version": "13"
            }
        }
    }
]
EOF
  ;;
buildx)
  if [ -e "$D/no-buildx" ]; then echo "docker: 'buildx' is not a docker command." >&2; exit 1; fi
  ref="$7"
  down "$ref"
  denied "$ref"
  if [ ! -e "$D/remote/$(enc "$ref")" ]; then echo "ERROR: $ref: not found" >&2; exit 1; fi
  cat <<EOF
{
  "name": "$ref",
  "manifest": {
    "schemaVersion": 2,
    "mediaType": "application/vnd.oci.image.index.v1+json",
    "digest": "sha256:18875a159d1065129e5fc13fc9057ced44987a49702813fa6ad9cf6eafedef07",
    "size": 855,
    "manifests": [
      {
        "mediaType": "application/vnd.oci.image.manifest.v1+json",
        "digest": "sha256:6d51fa876154e315c7318bf614442ab3065c64f0f6e87516665c69e4ea94a16f",
        "size": 480,
        "platform": {
          "architecture": "amd64",
          "os": "linux"
        }
      },
      {
        "mediaType": "application/vnd.oci.image.manifest.v1+json",
        "digest": "sha256:9800614dd6c0365b7951700360caffdbc76c1d4e4bbf875d4aacdeca8f71c919",
        "size": 836,
        "annotations": {
          "vnd.docker.reference.digest": "sha256:6d51fa876154e315c7318bf614442ab3065c64f0f6e87516665c69e4ea94a16f",
          "vnd.docker.reference.type": "attestation-manifest"
        },
        "platform": {
          "architecture": "unknown",
          "os": "unknown"
        }
      }
    ]
  },
  "image": {
    "created": "2024-09-26T21:31:42Z",
    "architecture": "amd64",
    "os": "linux",
    "config": {
      "Env": [
        "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
      ],
      "Cmd": [
        "sh"
      ],
      "Labels": {
        "org.opencontainers.image.revision": "deadbeef",
        "org.opencontainers.image.version": "1"
      }
    },
    "rootfs": {
      "type": "layers",
      "diff_ids": [
        "sha256:5a9bfd996c6d49c6c3cb4ddfb76e8d09cf16b6b7cf6601d1f2dffbdbc3edb5d4"
      ]
    }
  }
}
EOF
  ;;
manifest)
  ref="$4"
  down "$ref"
  denied "$ref"
  [ -e "$D/remote/$(enc "$ref")" ] || { echo "no such manifest: $ref" >&2; exit 1; }
  echo "{}"
  ;;
pull)
  ref="$3"
  down "$ref" pull
  denied "$ref" pull
  if [ ! -e "$D/remote/$(enc "$ref")" ]; then
    echo "Error response from daemon: failed to resolve reference \"$ref\": $ref: not found" >&2; exit 1
  fi
  echo "${ref##*:}: Pulling from ${ref%:*}"
  echo "Status: Downloaded newer image for $ref"
  ;;
image)
  case "$2" in
  ls) if [ -e "$D/images" ]; then cat "$D/images"; fi ;;
  rm) fail image-rm; echo "Untagged: $4" ;;
  inspect)
    ref="$6"
    if [ "$4" = '{{.Id}}' ]; then
      echo 'sha256:18875a159d1065129e5fc13fc9057ced44987a49702813fa6ad9cf6eafedef07'
      exit 0
    fi
    cat <<EOF
{"Id":"sha256:18875a159d1065129e5fc13fc9057ced44987a49702813fa6ad9cf6eafedef07","RepoTags":["$ref"],"RepoDigests":["${ref%:*}@sha256:18875a159d1065129e5fc13fc9057ced44987a49702813fa6ad9cf6eafedef07"],"Config":{"Labels":{"org.opencontainers.image.revision":"deadbeef","org.opencontainers.image.version":"1"}}}
EOF
    ;;
  esac
  ;;
pgid) ps -o pgid= -p $$ ;;
compose)
  if [ "$2" = version ]; then
    if [ -e "$D/compose-version" ]; then cat "$D/compose-version"; else echo 5.6.1; fi
    exit 0
  fi
  fail compose; echo " Container shop_prod_api-app-1 Started" >&2 ;;
network)
  name="$6"
  if [ ! -e "$D/network-$name" ]; then echo "Error response from daemon: network $name not found" >&2; exit 1; fi
  echo "$name"
  ;;
exec) fail exec ;;
stop) fail stop; echo "$4" ;;
rm) fail rm; echo "$3" ;;
*)
  echo "fakedocker: unexpected command: $*" >&2
  exit 64
  ;;
esac
