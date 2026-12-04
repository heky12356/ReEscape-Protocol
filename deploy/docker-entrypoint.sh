#!/bin/sh
set -eu

# Only prepare the mount roots as root. The application and initialization run
# as an unprivileged user; existing files keep their ownership and contents.
if [ "$(id -u)" = 0 ]; then
    mkdir -p /app/config /app/data
    chown 10001:10001 /app/config /app/data
    exec su-exec 10001:10001 "$0" "$@"
fi

initialize_config() {
    umask 077
    mkdir -p /app/config/character /app/config/skills /app/data/backups /app/data/images
    for name in runtime.env ai_profiles.json; do
        if [ ! -e "/app/config/$name" ]; then
            cp -n "/usr/local/share/reescape/$name" "/app/config/$name"
        fi
    done
    if [ ! -e /app/config/character/default.json ]; then
        cp -n /usr/local/share/reescape/character.default.json /app/config/character/default.json
    fi
}

if [ "$#" = 0 ]; then
    set -- bot
fi

case "$1" in
    init)
        initialize_config
        echo "配置已初始化；已有文件保持不变。请编辑 config/runtime.env 和 config/ai_profiles.json 后启动机器人。"
        ;;
    bot)
        initialize_config
        shift
        exec /usr/local/bin/reebot "$@"
        ;;
    datactl)
        shift
        exec /usr/local/bin/datactl "$@"
        ;;
    *)
        exec "$@"
        ;;
esac
