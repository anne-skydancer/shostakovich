#!/bin/sh
# SPDX-License-Identifier: GPL-3.0-only
#
# Init-neutral Linux chroot / container bootstrap for Shostakovich.
# Treats s6, dinit, OpenRC, and systemd as equal first-class peers (no Docker required).
#
# Usage inside the hardened Linux chroot:
#   sh linux-chroot-bootstrap.sh --init <s6|dinit|openrc|systemd> [--host radio.example.org]

set -eu

INIT_SYS=""
PUBLIC_HOST="localhost"

while [ "$#" -gt 0 ]; do
    case "$1" in
        --init)
            INIT_SYS="$2"
            shift 2
            ;;
        --host)
            PUBLIC_HOST="$2"
            shift 2
            ;;
        *)
            echo "Usage: $0 --init <s6|dinit|openrc|systemd> [--host <fqdn>]" >&2
            exit 1
            ;;
    esac
done

if [ -z "${INIT_SYS}" ]; then
    echo "error: specify --init <s6|dinit|openrc|systemd>" >&2
    exit 1
fi

if ! getent group shostakovich >/dev/null 2>&1; then
    groupadd -g 747 -r shostakovich 2>/dev/null || groupadd -r shostakovich
fi
if ! getent passwd shostakovich >/dev/null 2>&1; then
    useradd -u 747 -g shostakovich -r -d /var/db/shostakovich -s /sbin/nologin shostakovich 2>/dev/null || \
        useradd -g shostakovich -r -d /var/db/shostakovich -s /sbin/nologin shostakovich
fi

install -d -o shostakovich -g shostakovich -m 0750 /var/db/shostakovich
install -d -o shostakovich -g shostakovich -m 0755 /var/run/shostakovich
install -d -o shostakovich -g shostakovich -m 0755 /var/run/shostakovich/nginx
install -d -m 0755 /etc/nginx/conf.d

if [ ! -e /etc/nginx/conf.d/shostakovich.conf ]; then
    ln -s /var/run/shostakovich/nginx/shostakovich.conf /etc/nginx/conf.d/shostakovich.conf
fi

case "${INIT_SYS}" in
    s6)
        echo "==> Installing s6 service directories into /etc/s6/sv/..."
        install -d -m 0755 /etc/s6/sv/shostakovich-control /etc/s6/sv/shostakovich-runner
        install -m 0755 /usr/share/shostakovich/init/s6/shostakovich-control/run /etc/s6/sv/shostakovich-control/run
        install -m 0755 /usr/share/shostakovich/init/s6/shostakovich-runner/run  /etc/s6/sv/shostakovich-runner/run
        ;;
    dinit)
        echo "==> Installing dinit service descriptions into /etc/dinit.d/..."
        install -d -m 0755 /etc/dinit.d
        install -m 0644 /usr/share/shostakovich/init/dinit/shostakovich-control /etc/dinit.d/shostakovich-control
        install -m 0644 /usr/share/shostakovich/init/dinit/shostakovich-runner  /etc/dinit.d/shostakovich-runner
        ;;
    openrc)
        echo "==> Installing OpenRC init scripts into /etc/init.d/..."
        install -m 0755 /usr/share/shostakovich/init/openrc/shostakovich-control /etc/init.d/shostakovich-control
        install -m 0755 /usr/share/shostakovich/init/openrc/shostakovich-runner  /etc/init.d/shostakovich-runner
        rc-update add shostakovich-runner default || true
        rc-update add shostakovich-control default || true
        ;;
    systemd)
        echo "==> Enabling systemd units..."
        systemctl daemon-reload || true
        systemctl enable shostakovich-runner.service shostakovich-control.service || true
        ;;
    *)
        echo "error: unsupported --init '${INIT_SYS}' (expected s6, dinit, openrc, or systemd)" >&2
        exit 1
        ;;
esac

echo "==> Bootstrap complete for ${INIT_SYS}. Claim initial owner with:"
echo "    shostakovich setup --host ${PUBLIC_HOST} --email admin@example.org --password <min-10-chars>"
