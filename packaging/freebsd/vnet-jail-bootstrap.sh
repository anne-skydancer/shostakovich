#!/bin/sh
# SPDX-License-Identifier: GPL-3.0-only
#
# Turnkey inside-jail bootstrap for Shostakovich in a FreeBSD 14/15 VNET jail
# (ZFS or UFS). Run as root inside the target VNET jail after installing the
# `shostakovich` package from your Poudriere / pkg repository.
#
# Usage:
#   sh vnet-jail-bootstrap.sh --host radio.example.org --email admin@example.org

set -eu

PUBLIC_HOST="localhost"
ADMIN_EMAIL=""

while [ "$#" -gt 0 ]; do
    case "$1" in
        --host)
            PUBLIC_HOST="$2"
            shift 2
            ;;
        --email)
            ADMIN_EMAIL="$2"
            shift 2
            ;;
        *)
            echo "Usage: $0 [--host <fqdn>] [--email <owner-email>]" >&2
            exit 1
            ;;
    esac
done

echo "==> Configuring FreeBSD VNET jail directories for UID/GID 747 (shostakovich)..."
install -d -o shostakovich -g shostakovich -m 0750 /var/db/shostakovich
install -d -o shostakovich -g shostakovich -m 0755 /var/run/shostakovich
install -d -o shostakovich -g shostakovich -m 0755 /var/run/shostakovich/nginx
install -d -m 0755 /usr/local/etc/nginx/conf.d

# Wire stock nginx to include Shostakovich's portless stream & UI vhost config.
if [ ! -e /usr/local/etc/nginx/conf.d/shostakovich.conf ]; then
    ln -s /var/run/shostakovich/nginx/shostakovich.conf /usr/local/etc/nginx/conf.d/shostakovich.conf
fi

# Initialize local PostgreSQL inside the VNET jail if installed and uninitialized.
if command -v service >/dev/null 2>&1 && [ -x /usr/local/etc/rc.d/postgresql ]; then
    sysrc postgresql_enable="YES"
    if [ ! -d /var/db/postgres/data18 ] && [ ! -d /var/db/postgres/data17 ] && [ ! -d /var/db/postgres/data16 ]; then
        echo "==> Initializing local PostgreSQL cluster..."
        service postgresql initdb
    fi
    service postgresql start || service postgresql status
fi

sysrc nginx_enable="YES"
sysrc shostakovich_enable="YES"
sysrc shostakovich_sftp_listen=":2022"
sysrc shostakovich_public_host="${PUBLIC_HOST}"

echo "==> Starting Shostakovich services via FreeBSD rc.d..."
service shostakovich start || service shostakovich restart

if [ -n "${ADMIN_EMAIL}" ]; then
    echo "==> Ready for one-time owner claim (permanently disarms web setup):"
    echo "    su -m shostakovich -c '/usr/local/bin/shostakovich setup --host ${PUBLIC_HOST} --email ${ADMIN_EMAIL} --password <min-10-chars>'"
else
    echo "==> Visit https://${PUBLIC_HOST}/setup with /var/db/shostakovich/claim.token"
    echo "    or run: su -m shostakovich -c '/usr/local/bin/shostakovich setup --host ${PUBLIC_HOST} --email you@example.org --password <min-10-chars>'"
fi
