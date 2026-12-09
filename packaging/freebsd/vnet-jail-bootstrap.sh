#!/bin/sh
# SPDX-License-Identifier: GPL-3.0-only
#
# Turnkey inside-jail bootstrap for Shostakovich in a FreeBSD 14/15 VNET jail
# (ZFS or UFS). Run as root inside the target VNET jail after installing the
# `shostakovich` package from your Poudriere / pkg repository.
#
# Safe to run more than once: every step checks before it changes anything.
#
# Usage:
#   sh vnet-jail-bootstrap.sh --host radio.example.org --email admin@example.org

set -eu

PUBLIC_HOST="localhost"
ADMIN_EMAIL=""
NGINX_CONF="/usr/local/etc/nginx/nginx.conf"
NGINX_CONFD="/usr/local/etc/nginx/conf.d"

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

# The public host must be a bare hostname or IP: no scheme, port or path.
case "${PUBLIC_HOST}" in
    *[!A-Za-z0-9.:-]* | *://* | "")
        echo "error: --host must be a bare hostname or IP address (got '${PUBLIC_HOST}')" >&2
        exit 1
        ;;
esac
if printf '%s' "${PUBLIC_HOST}" | grep -Eq '^[^:]+:[0-9]+$'; then
    echo "error: --host must not include a port (got '${PUBLIC_HOST}')" >&2
    exit 1
fi

echo "==> Configuring directories for UID/GID 747 (shostakovich)..."
install -d -o shostakovich -g shostakovich -m 0750 /var/db/shostakovich
install -d -m 0755 "${NGINX_CONFD}"

# Older bootstraps symlinked the include into /var/run, which dangles after a
# reboot. shostakovich-nginx-reload now writes a real file there instead.
if [ -L "${NGINX_CONFD}/shostakovich.conf" ]; then
    echo "==> Removing legacy symlinked nginx include"
    rm -f "${NGINX_CONFD}/shostakovich.conf"
fi

# Stock FreeBSD nginx.conf does not include conf.d/. Add the include inside
# the http {} block once, keeping a backup of the original.
if [ ! -f "${NGINX_CONF}" ]; then
    echo "error: ${NGINX_CONF} not found; is www/nginx installed?" >&2
    exit 1
fi
if grep -Eq '^[[:space:]]*include[[:space:]]+(/usr/local/etc/nginx/)?conf\.d/\*\.conf;' "${NGINX_CONF}"; then
    echo "==> nginx already includes conf.d/*.conf"
else
    echo "==> Adding 'include conf.d/*.conf;' to the http block of ${NGINX_CONF}"
    cp -p "${NGINX_CONF}" "${NGINX_CONF}.pre-shostakovich"
    tmp="$(mktemp "${NGINX_CONF}.XXXXXX")"
    awk -v inc="    include ${NGINX_CONFD}/*.conf;" '
        !done && /^[[:space:]]*http[[:space:]]*\{/ { print; print inc; done = 1; next }
        { print }
        END { if (!done) exit 3 }
    ' "${NGINX_CONF}" > "${tmp}" || {
        rm -f "${tmp}"
        echo "error: could not find the http { block in ${NGINX_CONF}; add 'include ${NGINX_CONFD}/*.conf;' by hand" >&2
        exit 1
    }
    chmod 0644 "${tmp}"
    mv "${tmp}" "${NGINX_CONF}"
fi

echo "==> Checking nginx configuration"
if ! /usr/local/sbin/nginx -t; then
    if [ -f "${NGINX_CONF}.pre-shostakovich" ]; then
        echo "error: nginx -t failed; restoring ${NGINX_CONF}.pre-shostakovich" >&2
        cp -p "${NGINX_CONF}.pre-shostakovich" "${NGINX_CONF}"
    fi
    exit 1
fi

sysrc nginx_enable="YES"
sysrc shostakovich_enable="YES"
sysrc shostakovich_sftp_listen=":2022"
sysrc shostakovich_public_host="${PUBLIC_HOST}"

echo "==> Starting nginx and Shostakovich via rc.d..."
service nginx start || service nginx reload
service shostakovich start || service shostakovich restart

# No TLS yet: the setup page is served over plain HTTP. Use it on a trusted
# network only, or put the jail behind a TLS-terminating proxy.
if [ -n "${ADMIN_EMAIL}" ]; then
    echo "==> Ready for one-time owner claim (permanently disarms web setup):"
    echo "    su -m shostakovich -c '/usr/local/bin/shostakovich setup --host ${PUBLIC_HOST} --email ${ADMIN_EMAIL} --password <min-10-chars>'"
else
    echo "==> Visit http://${PUBLIC_HOST}/setup with the token in /var/db/shostakovich/claim.token"
    echo "    or run: su -m shostakovich -c '/usr/local/bin/shostakovich setup --host ${PUBLIC_HOST} --email you@example.org --password <min-10-chars>'"
fi
