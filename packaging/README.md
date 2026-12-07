# `packaging/` — Native Packages, Service Definitions & Edge Templates

Shostakovich deploys natively inside **FreeBSD VNET jails** and **hardened Linux chroots** (plus WSL2) without Docker.

Planned subdirectories:
- `freebsd/` — `pkg` manifests and FreeBSD `rc.d` (`rc.subr` + `daemon(8)`) service scripts.
- `s6/` — First-class `s6` run/finish service directories.
- `dinit/` — First-class `dinit` service descriptions.
- `openrc/` — First-class OpenRC `init.d` / `conf.d` scripts.
- `systemd/` — `systemd` unit files.
- `arch/` — Arch Linux `PKGBUILD` for source builds.
- `deb/` & `rpm/` — Debian/Ubuntu and Fedora/RHEL/openSUSE binary package specs.
- `nginx/` — Stock `nginx` edge configuration templates (TLS, `/listen/*` Icecast streaming, static HLS, `X-Accel-Redirect`, and `stream` TLS SNI DJ routing) and privilege-separated reload helper spec.

See [../docs/ARCHITECTURE.md](../docs/ARCHITECTURE.md) for full contracts.
