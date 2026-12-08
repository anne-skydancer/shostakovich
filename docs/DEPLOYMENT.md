# Deploying Shostakovich (`v0.1.0`)

Shostakovich deploys natively inside **FreeBSD 14/15 VNET jails** (`ZFS` or `UFS`) and **hardened Linux chroots** (`s6`, `dinit`, `OpenRC`, or `systemd`) with **zero Docker dependencies** and **zero third-party/social bloat**.

---

## 1. FreeBSD 14/15 VNET Jail (`ZFS` or `UFS`)

1. Install the built Poudriere package (`audio/shostakovich`) inside your VNET jail:
   ```sh
   pkg install shostakovich
   ```
   This creates `shostakovich:shostakovich` (`UID/GID 747`) and pulls in stock `icecast`, `nginx`, `postgresql`, and `ffmpeg`.
2. Run the VNET jail bootstrap helper:
   ```sh
   sh /usr/local/share/shostakovich/freebsd/vnet-jail-bootstrap.sh --host radio.example.org
   ```
3. Claim the platform once (permanently writes `OWNED.lock` and disarms `/setup`):
   ```sh
   su -m shostakovich -c "shostakovich setup --host radio.example.org --email you@example.org --password 'your-strong-passphrase'"
   ```
4. For off-jail ZFS or UFS media datasets (`nullfs` mounts), generate exact host commands from either the Web Studio (*Storage & Off-Jail Guide*) or the CLI:
   ```sh
   shostakovich storage-example
   ```

---

## 2. Hardened Linux Chroot (`s6`, `dinit`, `OpenRC`, `systemd`)

Build from `packaging/arch/PKGBUILD`, `packaging/debian`, or `packaging/rpm/shostakovich.spec`, then run inside the chroot:

```sh
sh /usr/share/shostakovich/chroot/linux-chroot-bootstrap.sh --init s6 --host radio.example.org
# (--init accepts s6, dinit, openrc, or systemd on equal footing)
```

`shostakovich-control` and `shostakovich-runner` self-apply `PR_SET_NO_NEW_PRIVS`, `PR_SET_DUMPABLE(0)`, and Linux Landlock filesystem scoping independently of whichever init system launches them.

---

## 3. Portless Stream URLs & MP3 Encoder Choice

* **Portless External Stream URLs:**
  * Plain HTTP (for hardware internet radios & external players): `http://<host>/<station>/stream/radio.mp3`
  * HTTPS (for browsers & public player): `https://<host>/<station>/stream/radio.mp3`
  * Ogg Vorbis (`oxivorbis` / `libvorbis 1.3.7`): `http(s)://<host>/<station>/stream/radio.ogg`
  * Static NowPlaying JSON: `http(s)://<host>/<station>/nowplaying.json`
  * Static RSS 2.0 Podcast XML: `http(s)://<host>/<station>/podcast.xml`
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

## 5. End-to-End Live Multi-Daemon Qualification (`shostakovich qualify`)

Verify the complete live runtime stack (`shostakovich-control` + `shostakovich-runner` + `shostakovich-engine` + loopback `icecast` + `nginx` + SFTP + BS.1770 loudness + sacred gapless album playback + mid-album crash resume + WebDJ takeover + RSS 2.0 podcast delivery) on any host or inside a clean jail/chroot:

```sh
shostakovich qualify
```
