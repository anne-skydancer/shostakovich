# `web/` — Clean-Room Management UI & Public Station Pages

This directory houses the ahead-of-time compiled frontend application (Vue 3 + TypeScript, clean-room `GPL-3.0` implementation):

- **First-Owner Setup Wizard:** Guided one-time claim flow (permanently disarmed after completion).
- **Platform Administration:** Multi-station management, Storage Locations wizard (with tailored FreeBSD UFS/ZFS & init-neutral Linux host instructions), opt-in Metadata Services, RBAC, backups, and edge health.
- **Station Management:** Media manager, playlists & classical album blocks, IANA timezone/DST calendar scheduler, DSP preset & chain controls, Lua 5.4 script hooks, Icecast mounts & HLS variants, DJ accounts, WebDJ, podcasts, and listener analytics.
- **Public Pages:** Stream player, embeddable widgets, song history, schedule, and listener song requests.

See [../docs/ARCHITECTURE.md](../docs/ARCHITECTURE.md) for full contracts.
