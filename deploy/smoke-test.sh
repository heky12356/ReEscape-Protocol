#!/bin/sh
# Run after building the image. Tests only use disposable Docker volumes.
set -eu

image=${1:-reescape-protocol:local}
suffix="$(date +%s)-$$"
container="ree-smoke-$suffix"
config_volume="ree-smoke-config-$suffix"
data_volume="ree-smoke-data-$suffix"

cleanup() {
    status=$?
    trap - EXIT INT TERM
    if [ "$status" -ne 0 ]; then
        docker logs "$container" 2>/dev/null || true
    fi
    docker rm -f "$container" >/dev/null 2>&1 || true
    docker volume rm "$config_volume" "$data_volume" >/dev/null 2>&1 || true
    exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

docker volume create "$config_volume" >/dev/null
docker volume create "$data_volume" >/dev/null

run_once() {
    docker run --rm --network none \
        -v "$config_volume:/app/config" -v "$data_volume:/app/data" "$image" "$@"
}

run_once init
run_once sh -ec '
    test -f /app/config/runtime.env
    test -f /app/config/ai_profiles.json
    test -f /app/config/character/default.json
    test -d /app/config/skills
    sed -i "s|^ONEBOT_WS_URL=.*|ONEBOT_WS_URL=ws://127.0.0.1:1/|" /app/config/runtime.env
    printf "\n# keep-this-config\nADMIN_API_KEY=deployment-smoke-test\n" >> /app/config/runtime.env
    sha256sum /app/config/runtime.env /app/config/ai_profiles.json /app/config/character/default.json > /app/data/config.sha256
'
run_once init
run_once sh -ec 'sha256sum -c /app/data/config.sha256'

docker run -d --name "$container" --network none \
    -v "$config_volume:/app/config" -v "$data_volume:/app/data" "$image" >/dev/null

wait_for_health() {
    attempt=0
    until docker exec "$container" wget -q -T 2 -O /dev/null http://127.0.0.1:8088/healthz; do
        attempt=$((attempt + 1))
        if [ "$attempt" -ge 30 ]; then
            echo "Application did not become healthy" >&2
            return 1
        fi
        sleep 1
    done
}

wait_for_health
docker exec "$container" sh -ec '
    test "$(awk "/^Uid:/{print \$2}" /proc/1/status)" = 10001
    wget -q -O - http://127.0.0.1:8088/ | grep -q "id=\"root\""
    test -s /app/data/runtime.sqlite
    test ! -d /app/logs
    # Loading a profile can normalize its JSON. Record the running app version
    # version before testing persistence across a restart.
    sha256sum /app/config/runtime.env /app/config/ai_profiles.json /app/config/character/default.json > /app/data/config.sha256
'
# SIGTERM must finish the shutdown path and release database locks.
docker stop -t 60 "$container" >/dev/null
test "$(docker inspect -f '{{.State.ExitCode}}' "$container")" = 0
run_once datactl backup-sqlite --data-dir /app/data --sqlite-path /app/data/runtime.sqlite \
    --output /app/data/backups/smoke.sqlite
run_once datactl validate-sqlite --source /app/data/backups/smoke.sqlite

docker start "$container" >/dev/null
wait_for_health
docker stop -t 60 "$container" >/dev/null
test "$(docker inspect -f '{{.State.ExitCode}}' "$container")" = 0
run_once sh -ec 'sha256sum -c /app/data/config.sha256'
echo "Container initialization, frontend, non-root process, SQLite backup and restart checks passed."
