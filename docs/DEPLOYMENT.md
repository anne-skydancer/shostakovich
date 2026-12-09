# Deploying Shostakovich (`v0.1.0`)

Shostakovich deploys natively inside **FreeBSD 14/15 VNET jails** (`ZFS` or `UFS`). Linux chroot packaging (`s6`, `dinit`, `OpenRC`, `systemd`) exists but is **not yet installable as shipped** (see section 2). There are no Docker dependencies and no third-party or social integrations.

> [!WARNING]
> v0.1 has **no TLS** and **no per-user permission checks**. Run it on a trusted network, or behind a TLS-terminating proxy that you control, and give logins only to people you would trust with full admin rights.

---

## 1. FreeBSD 14/15 VNET Jail (`ZFS` or `UFS`)

1. Install the built Poudriere package (`audio/shostakovich`) inside your VNET jail:
   ```sh
   pkg install shostakovich
   ```
   This creates `shostakovich:shostakovich` (`UID/GID 747`) and pulls in stock `icecast`, `nginx` and `ffmpeg`. PostgreSQL is optional (port option `PGSQL`, off by default); without it, state lives in `/var/db/shostakovich/platform_state.json`.
2. Run the VNET jail bootstrap helper. It is safe to re-run. It adds `include /usr/local/etc/nginx/conf.d/*.conf;` to the `http {}` block of `nginx.conf` (keeping `nginx.conf.pre-shostakovich` as a backup), checks the config with `nginx -t`, and starts nginx and Shostakovich:
   ```sh
   sh /usr/local/share/shostakovich/freebsd/vnet-jail-bootstrap.sh --host radio.example.org
   ```
   The `shostakovich` service starts three processes: `shostakovich-nginx-reload` (root, installs the generated nginx config and reloads nginx when stations change), `shostakovich-runner` and `shostakovich-control` (both unprivileged). Check them with `service shostakovich status`, and check the last nginx reload with `GET /api/v1/system/edge`.
3. Claim the platform once (permanently writes `OWNED.lock` and disarms `/setup`):
   ```sh
   su -m shostakovich -c "shostakovich setup --host radio.example.org --email you@example.org --password 'your-strong-passphrase'"
   ```
4. For off-jail ZFS or UFS media datasets (`nullfs` mounts), generate exact host commands from either the Web Studio (*Storage & Off-Jail Guide*) or the CLI:
   ```sh
   shostakovich storage-example
   ```

---

## 2. Linux Chroot (`s6`, `dinit`, `OpenRC`, `systemd`): not yet installable

> [!CAUTION]
> The Linux packages do not install and start correctly in v0.1. The builds need vendored crates, the chroot is not populated with binaries, and the `dinit` file drops root before `chroot`. These are tracked in the remediation plan (Stage L). The steps below describe the intended flow.

Build from `packaging/arch/PKGBUILD`, `packaging/debian`, or `packaging/rpm/shostakovich.spec`, then run inside the chroot:

```sh
sh /usr/share/shostakovich/chroot/linux-chroot-bootstrap.sh --init s6 --host radio.example.org
# (--init accepts s6, dinit, openrc, or systemd on equal footing)
```

The service definitions set `no_new_privs`. The daemons do **not** yet apply their own Landlock or seccomp policy.

---

## 3. Portless Stream URLs & MP3 Encoder Choice

* **Portless External Stream URLs:**
  * Plain HTTP (for hardware internet radios & external players): `http://<host>/<station>/stream/radio.mp3`
  * HTTPS: not served in v0.1 (no TLS yet)
  * Ogg Vorbis (`oxivorbis` / `libvorbis 1.3.7`): `http://<host>/<station>/stream/radio.ogg`
  * Static NowPlaying JSON: `http://<host>/<station>/nowplaying.json`
  * Static RSS 2.0 Podcast XML: `http://<host>/<station>/podcast.xml` (episode audio downloads do not work yet; see README, Known limitations)
  * Icecast admin pages and source connections are **not** reachable through nginx: `/<station>/stream/admin` returns 403 and stream URLs accept only `GET` and `HEAD`.
* **Per-Mount Pure-Rust MP3 Encoder Selection (`mp3lame_rs` vs `rusty_mp3`):**
  Each MP3 mount can independently select:
  * `mp3lame_rs` — Classical & orchestral reference psychoacoustic port of `libmp3lame 3.100` (default for `classical` stations).
  * `rusty_mp3` — High-speed general-music pure-Rust MP3 encoder (default for `general_radio` / `talk_podcast` stations).
  ```sh
  shostakovich mount set --station symphony --path /classical.mp3 --format mp3 --mp3-encoder mp3lame_rs --bitrate 192
  shostakovich mount set --station symphony --path /general.mp3   --format mp3 --mp3-encoder rusty_mp3  --bitrate 192
  ```

---

## 4. Unified Bulk SFTP (No Separate SFTP Account Required)

Enable **Allow file operations via SFTP** on any Shostakovich user account:
```sh
shostakovich user sftp --email you@example.org --enable=true
```
Then connect with your normal Shostakovich email + password (or profile SSH public key):
```sh
sftp -P 2022 you@example.org@radio.example.org:/symphony/
```
Uploading `Artist/Album/1-01 Track.flac` automatically triggers hierarchy scanning and offline ITU-R BS.1770-4 track + album loudness analysis.

---

## 5. Self-Test (`shostakovich qualify`)

Runs the control plane, runner, engine, loopback `icecast`, SFTP, BS.1770 loudness analysis, gapless album playback, mid-album crash resume, WebDJ takeover and podcast feed together in a scratch folder:

```sh
shostakovich qualify
```

> [!NOTE]
> `qualify` starts its own processes and falls back to an embedded stand-in when Icecast is not installed. A pass shows the components work together; it does **not** prove that the installed rc.d services, the real Icecast or nginx are configured correctly.
