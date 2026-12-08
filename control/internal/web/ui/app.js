// SPDX-License-Identifier: GPL-3.0-only
// Clean-room Vue 3 management SPA served 100% locally (zero external CDNs).

import { createApp, reactive, computed, onMounted } from "/ui/vendor/vue.esm-browser.prod.js";

const App = {
  setup() {
    const state = reactive({
      loading: true,
      unclaimed: false,
      authedUser: null,
      activeTab: "stations",
      selectedSlug: "",
      flashError: "",
      flashSuccess: "",

      loginForm: { email: "", password: "" },
      stationForm: {
        slug: "",
        name: "",
        genre: "Classical",
        timezone: "UTC",
        dsp_preset: "classical",
        enable_hls: true,
      },
      playlistForm: {
        name: "",
        play_mode: "album_shuffle",
        priority: 20,
        weight: 10,
        inter_album_pause_ms: 2500,
        avoid_same_track_minutes: 180,
        avoid_same_album_minutes: 720,
        avoid_same_artist_minutes: 60,
        avoid_same_composer: false,
        artist_folder: "",
        album_folder: "",
        recurrence_kind: "",
        start_time_local: "",
        end_time_local: "",
      },
      queueForm: { artist_folder: "", album_folder: "", track_relative_path: "" },
      djForm: { username: "", password: "", display_name: "" },
      luaForm: { slot: "main", is_enabled: true, script_source: "" },
      userForm: { email: "", display_name: "", password: "", is_platform_admin: false, can_use_sftp: false },
      sshKeyInput: {},
      hostGuideForm: {
        OS: "freebsd_zfs",
        Access: "managed",
        ContainerName: "streaming-server",
        ContainerRoot: "/usr/local/jails/streaming-server",
        HostPath: "/tank/streaming-server/media",
        ZFSDataset: "tank/streaming-server/media",
        InsideMountPath: "/var/db/shostakovich/locations/media",
        AppUID: 747,
        AppGID: 747,
        JailLayout: "jail_conf_d",
      },
      renderedHostCmds: "",

      stations: [],
      catalog: { albums: [] },
      quarantined: [],
      djs: [],
      users: [],
      locations: [],
      metadataServices: [],
      sftpInfo: { enabled: true, port: 2022, host_key: "" },
    });

    const currentStation = computed(() =>
      state.stations.find((s) => s.slug === state.selectedSlug) || state.stations[0] || null
    );

    function notifyOk(msg) {
      state.flashError = "";
      state.flashSuccess = msg;
    }
    function notifyErr(msg) {
      state.flashSuccess = "";
      state.flashError = msg;
    }

    async function api(path, opts = {}) {
      const res = await fetch(path, {
        headers: { "Content-Type": "application/json", ...(opts.headers || {}) },
        ...opts,
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        throw new Error(data.error || `HTTP ${res.status}`);
      }
      return data;
    }

    async function bootstrap() {
      state.loading = true;
      try {
        const h = await api("/api/v1/health");
        state.unclaimed = !!h.unclaimed;
        if (state.unclaimed) {
          window.location.href = "/setup";
          return;
        }
        if (h.sftp) {
          state.sftpInfo = h.sftp;
        }
        await refreshAll();
      } catch (_) {
        state.authedUser = null;
      } finally {
        state.loading = false;
      }
    }

    async function refreshAll() {
      const [stations, users, locs, meta] = await Promise.all([
        api("/api/v1/stations"),
        api("/api/v1/users"),
        api("/api/v1/storage-locations"),
        api("/api/v1/settings/metadata-services"),
      ]);
      state.authedUser = true;
      state.stations = stations || [];
      state.users = users || [];
      state.locations = locs || [];
      state.metadataServices = meta || [];
      if (!state.selectedSlug && state.stations.length > 0) {
        state.selectedSlug = state.stations[0].slug;
      }
      if (state.selectedSlug) {
        await refreshStationDetails(state.selectedSlug);
      }
    }

    async function refreshStationDetails(slug) {
      if (!slug) return;
      const [cat, quar, djs] = await Promise.all([
        api(`/api/v1/stations/${slug}/library`),
        api(`/api/v1/stations/${slug}/quarantined-media`),
        api(`/api/v1/stations/${slug}/djs`),
      ]);
      state.catalog = cat || { albums: [] };
      state.quarantined = quar || [];
      state.djs = djs || [];
    }

    async function login() {
      try {
        await api("/api/v1/auth/login", {
          method: "POST",
          body: JSON.stringify(state.loginForm),
        });
        state.loginForm.password = "";
        notifyOk("Signed in.");
        await refreshAll();
      } catch (e) {
        notifyErr(e.message);
      }
    }

    async function createStation() {
      try {
        const st = await api("/api/v1/stations", {
          method: "POST",
          body: JSON.stringify(state.stationForm),
        });
        state.selectedSlug = st.slug;
        state.stationForm.slug = "";
        state.stationForm.name = "";
        notifyOk(`Created station "${st.name}" with portless stream routing.`);
        await refreshAll();
      } catch (e) {
        notifyErr(e.message);
      }
    }

    async function savePlaylist() {
      const st = currentStation.value;
      if (!st) return;
      try {
        const scopes = [];
        if (state.playlistForm.artist_folder || state.playlistForm.album_folder) {
          scopes.push({
            artist_folder: state.playlistForm.artist_folder,
            album_folder: state.playlistForm.album_folder,
          });
        }
        const schedules = [];
        if (state.playlistForm.start_time_local && state.playlistForm.end_time_local) {
          schedules.push({
            recurrence_kind: state.playlistForm.recurrence_kind || "weekly",
            start_time_local: state.playlistForm.start_time_local,
            end_time_local: state.playlistForm.end_time_local,
          });
        }
        await api(`/api/v1/stations/${st.slug}/playlists`, {
          method: "POST",
          body: JSON.stringify({
            name: state.playlistForm.name,
            is_enabled: true,
            play_mode: state.playlistForm.play_mode,
            priority: Number(state.playlistForm.priority),
            weight: Number(state.playlistForm.weight),
            inter_album_pause_ms: Number(state.playlistForm.inter_album_pause_ms),
            avoid_same_track_minutes: Number(state.playlistForm.avoid_same_track_minutes),
            avoid_same_album_minutes: Number(state.playlistForm.avoid_same_album_minutes),
            avoid_same_artist_minutes: Number(state.playlistForm.avoid_same_artist_minutes),
            avoid_same_composer: !!state.playlistForm.avoid_same_composer,
            scopes,
            schedules,
          }),
        });
        notifyOk("Saved Broadcast-Unit playlist (in-progress albums always play to completion).");
        await refreshAll();
      } catch (e) {
        notifyErr(e.message);
      }
    }

    async function queueNextUnit(artistFolder, albumFolder) {
      const st = currentStation.value;
      if (!st) return;
      try {
        await api(`/api/v1/stations/${st.slug}/queue-next`, {
          method: "POST",
          body: JSON.stringify({
            artist_folder: artistFolder ?? state.queueForm.artist_folder,
            album_folder: albumFolder ?? state.queueForm.album_folder,
            track_relative_path: state.queueForm.track_relative_path,
          }),
        });
        notifyOk("Queued after active Broadcast Unit completes.");
      } catch (e) {
        notifyErr(e.message);
      }
    }

    async function skipAction(kind) {
      const st = currentStation.value;
      if (!st) return;
      try {
        await api(`/api/v1/stations/${st.slug}/${kind}`, { method: "POST", body: "{}" });
        notifyOk(kind === "skip-album" ? "Interrupted current album unit." : "Skipped current track.");
      } catch (e) {
        notifyErr(e.message);
      }
    }

    async function uploadBrowserFiles(ev) {
      const st = currentStation.value;
      if (!st || !ev.target.files?.length) return;
      const fd = new FormData();
      for (const f of ev.target.files) {
        const rel = f.webkitRelativePath || f.name;
        fd.append("files", f, rel);
        fd.append("paths", rel);
      }
      try {
        const res = await fetch(`/api/v1/stations/${st.slug}/files/upload`, {
          method: "POST",
          body: fd,
        });
        const data = await res.json();
        if (!res.ok) throw new Error(data.error || "upload failed");
        notifyOk(`Uploaded ${data.uploaded_count} file(s); background scan queued.`);
        await refreshStationDetails(st.slug);
      } catch (e) {
        notifyErr(e.message);
      }
    }

    async function runLoudnessScan() {
      const st = currentStation.value;
      if (!st) return;
      try {
        const res = await api(`/api/v1/stations/${st.slug}/analyze`, { method: "POST", body: "{}" });
        notifyOk(`BS.1770 scan complete: ${res.tracks_analyzed} tracks (${res.clipped_tracks} clipped, ${res.encrypted_drm} DRM).`);
        await refreshStationDetails(st.slug);
      } catch (e) {
        notifyErr(e.message);
      }
    }

    async function toggleUserSFTP(u, enabled) {
      try {
        const key = state.sshKeyInput[u.email] || "";
        await api("/api/v1/users/sftp-access", {
          method: "POST",
          body: JSON.stringify({
            email: u.email,
            can_use_sftp: enabled,
            ssh_authorized_key: key,
          }),
        });
        state.sshKeyInput[u.email] = "";
        notifyOk(`Updated SFTP file-operations permission for ${u.email} -> ${enabled ? "ENABLED" : "DISABLED"}.`);
        await refreshAll();
      } catch (e) {
        notifyErr(e.message);
      }
    }

    async function createUser() {
      try {
        await api("/api/v1/users", {
          method: "POST",
          body: JSON.stringify(state.userForm),
        });
        state.userForm = { email: "", display_name: "", password: "", is_platform_admin: false, can_use_sftp: false };
        notifyOk("Created user account.");
        await refreshAll();
      } catch (e) {
        notifyErr(e.message);
      }
    }

    async function saveDSP(st) {
      try {
        await api(`/api/v1/stations/${st.slug}/dsp`, {
          method: "POST",
          body: JSON.stringify({
            dsp_preset: st.dsp_preset,
            share_encoders: st.share_encoders,
            record_live_dj: st.record_live_dj,
            dj_crossfade_ms: Number(st.dj_crossfade_ms),
          }),
        });
        notifyOk("Updated open broadcast DSP & encoder-sharing settings.");
      } catch (e) {
        notifyErr(e.message);
      }
    }

    async function saveDJ() {
      const st = currentStation.value;
      if (!st) return;
      try {
        await api(`/api/v1/stations/${st.slug}/djs`, {
          method: "POST",
          body: JSON.stringify(state.djForm),
        });
        state.djForm = { username: "", password: "", display_name: "" };
        notifyOk("Saved Live DJ streamer credentials.");
        await refreshStationDetails(st.slug);
      } catch (e) {
        notifyErr(e.message);
      }
    }

    async function saveLua() {
      const st = currentStation.value;
      if (!st) return;
      try {
        await api(`/api/v1/stations/${st.slug}/lua-hooks`, {
          method: "POST",
          body: JSON.stringify(state.luaForm),
        });
        notifyOk(`Validated and saved Lua 5.4 slot [${state.luaForm.slot}].`);
        await refreshAll();
      } catch (e) {
        notifyErr(e.message);
      }
    }

    async function generateHostCommands() {
      try {
        const res = await api("/api/v1/storage-locations/host-commands", {
          method: "POST",
          body: JSON.stringify(state.hostGuideForm),
        });
        state.renderedHostCmds = res.commands;
      } catch (e) {
        notifyErr(e.message);
      }
    }

    async function verifyMounts() {
      try {
        state.locations = await api("/api/v1/storage-locations/verify", { method: "POST", body: "{}" });
        notifyOk("Verified all storage mount sentinels.");
      } catch (e) {
        notifyErr(e.message);
      }
    }

    async function updateMetadataSvc(svc) {
      try {
        await api("/api/v1/settings/metadata-services", {
          method: "POST",
          body: JSON.stringify({
            service_key: svc.service_key,
            enabled: svc.enabled,
            endpoint_url: svc.endpoint_url,
            contact_user_agent: svc.contact_user_agent || "",
            api_key: svc._newKey || "",
          }),
        });
        svc._newKey = "";
        notifyOk(`Updated ${svc.service_key} (enabled=${svc.enabled}).`);
        await refreshAll();
      } catch (e) {
        notifyErr(e.message);
      }
    }

    onMounted(bootstrap);

    return {
      state,
      currentStation,
      login,
      createStation,
      refreshStationDetails,
      savePlaylist,
      queueNextUnit,
      skipAction,
      uploadBrowserFiles,
      runLoudnessScan,
      toggleUserSFTP,
      createUser,
      saveDSP,
      saveDJ,
      saveLua,
      generateHostCommands,
      verifyMounts,
      updateMetadataSvc,
    };
  },
  template: `
    <div>
      <header class="topbar">
        <div class="brand">
          <span>Shostakovich</span>
          <span class="badge ok">GPL-3.0 Clean-Room</span>
        </div>
        <div class="row" v-if="state.authedUser && state.stations.length">
          <span class="muted">Active Station:</span>
          <select style="width:auto;margin:0" v-model="state.selectedSlug" @change="refreshStationDetails(state.selectedSlug)">
            <option v-for="s in state.stations" :key="s.slug" :value="s.slug">{{ s.name }} ({{ s.slug }})</option>
          </select>
          <a v-if="currentStation" class="btn" :href="'/public/' + currentStation.slug" target="_blank">Open Public Player</a>
        </div>
      </header>

      <div class="main" v-if="!state.loading && !state.authedUser">
        <div class="card" style="max-width:440px;margin:2rem auto">
          <h2>Sign In</h2>
          <div v-if="state.flashError" class="alert error">{{ state.flashError }}</div>
          <label>Email</label>
          <input type="email" v-model="state.loginForm.email" placeholder="owner@example.net">
          <label>Password</label>
          <input type="password" v-model="state.loginForm.password" @keyup.enter="login">
          <button class="btn primary" @click="login">Sign In</button>
        </div>
      </div>

      <div class="shell" v-if="state.authedUser">
        <nav class="nav">
          <button :class="{active: state.activeTab==='stations'}" @click="state.activeTab='stations'">Stations & Streams</button>
          <button :class="{active: state.activeTab==='playlists'}" @click="state.activeTab='playlists'">Playlists & Album Shuffle</button>
          <button :class="{active: state.activeTab==='media'}" @click="state.activeTab='media'">Media & Bulk SFTP</button>
          <button :class="{active: state.activeTab==='dsp'}" @click="state.activeTab='dsp'">Broadcast DSP, DJ & Lua</button>
          <button :class="{active: state.activeTab==='users'}" @click="state.activeTab='users'">Users & SFTP Toggle</button>
          <button :class="{active: state.activeTab==='storage'}" @click="state.activeTab='storage'">Storage & Host Mounts</button>
          <button :class="{active: state.activeTab==='metadata'}" @click="state.activeTab='metadata'">Metadata Services</button>
        </nav>

        <main class="main">
          <div v-if="state.flashError" class="alert error">{{ state.flashError }}</div>
          <div v-if="state.flashSuccess" class="alert success">{{ state.flashSuccess }}</div>

          <!-- 1. STATIONS & PORTLESS STREAM URLS -->
          <section v-if="state.activeTab==='stations'">
            <div class="card" v-if="currentStation">
              <div class="between">
                <div>
                  <h2>{{ currentStation.name }} <span class="badge">{{ currentStation.dsp_preset }}</span></h2>
                  <p class="muted">Portless plain-HTTP & HTTPS external stream URLs (no port numbers exposed):</p>
                </div>
                <div class="row">
                  <button class="btn" @click="skipAction('skip-track')">Skip Track</button>
                  <button class="btn danger" @click="skipAction('skip-album')">Interrupt / Skip Whole Album</button>
                </div>
              </div>
              <ul>
                <li v-for="u in currentStation.stream_urls_http" :key="u"><code>{{ u }}</code> (HTTP :80 direct)</li>
                <li v-for="u in currentStation.stream_urls_https" :key="u"><code>{{ u }}</code> (HTTPS :443)</li>
              </ul>
            </div>

            <div class="card">
              <h3>Create New Station</h3>
              <div class="grid-3">
                <div><label>Slug</label><input type="text" v-model="state.stationForm.slug" placeholder="classical"></div>
                <div><label>Display Name</label><input type="text" v-model="state.stationForm.name" placeholder="Symphony Hall"></div>
                <div><label>Timezone (IANA)</label><input type="text" v-model="state.stationForm.timezone" placeholder="Europe/Rome"></div>
              </div>
              <div class="grid-2">
                <div>
                  <label>Open Broadcast DSP Preset</label>
                  <select v-model="state.stationForm.dsp_preset">
                    <option value="classical">Classical (Album-LUFS, Dynamic Range Preserved)</option>
                    <option value="general_radio">General Radio (Gated AGC + 4-Band M/S + Mono-Bass)</option>
                    <option value="talk_podcast">Talk / Podcast (Voice Gate + Speech Presence)</option>
                  </select>
                </div>
                <div class="row" style="padding-top:1.3rem">
                  <label><input type="checkbox" v-model="state.stationForm.enable_hls"> Enable Independent Multi-Bitrate HLS</label>
                </div>
              </div>
              <button class="btn primary" @click="createStation">Create Station</button>
            </div>
          </section>

          <!-- 2. BROADCAST-UNIT PLAYLISTS & ALBUM SHUFFLE -->
          <section v-if="state.activeTab==='playlists' && currentStation">
            <div class="card">
              <h2>Playlists on {{ currentStation.name }}</h2>
              <p class="muted">Started albums always play to completion before switching to a newly scheduled playlist. Jingles never interrupt mid-album.</p>
              <table>
                <thead>
                  <tr><th>Name</th><th>Playback Unit Mode</th><th>Priority Tier</th><th>Weight</th><th>Inter-Album Pause</th><th>Anti-Repeat (Alb / Art)</th></tr>
                </thead>
                <tbody>
                  <tr v-for="p in currentStation.playlists" :key="p.id">
                    <td><strong>{{ p.name }}</strong></td>
                    <td><code>{{ p.play_mode }}</code></td>
                    <td>{{ p.priority }}</td>
                    <td>{{ p.weight }}</td>
                    <td>{{ p.inter_album_pause_ms }} ms</td>
                    <td>{{ p.avoid_same_album_minutes }}m / {{ p.avoid_same_artist_minutes }}m</td>
                  </tr>
                </tbody>
              </table>
            </div>

            <div class="card">
              <h3>Create / Update Broadcast-Unit Playlist</h3>
              <div class="grid-3">
                <div><label>Playlist Name</label><input type="text" v-model="state.playlistForm.name" placeholder="All-Verdi Opera Special"></div>
                <div>
                  <label>Playback Mode</label>
                  <select v-model="state.playlistForm.play_mode">
                    <option value="album_shuffle">Album Shuffle (Random Whole Albums, Sequential Tracks)</option>
                    <option value="track_shuffle">Track Shuffle (Random Individual Tracks)</option>
                    <option value="album_sequential">Album Sequential</option>
                    <option value="track_sequential">Track Sequential</option>
                  </select>
                </div>
                <div><label>Inter-Album Breathing Pause (ms)</label><input type="number" v-model="state.playlistForm.inter_album_pause_ms"></div>
              </div>
              <div class="grid-3">
                <div><label>Strict Priority Tier (1..100)</label><input type="number" v-model="state.playlistForm.priority"></div>
                <div><label>Equal-Tier Weight (1..100)</label><input type="number" v-model="state.playlistForm.weight"></div>
                <div><label>Artist Cooldown Minutes (0 = All-Verdi/Single-Artist)</label><input type="number" v-model="state.playlistForm.avoid_same_artist_minutes"></div>
              </div>
              <div class="grid-2">
                <div><label>Scope: Artist Folder (optional, e.g. Verdi or Queen)</label><input type="text" v-model="state.playlistForm.artist_folder"></div>
                <div><label>Scope: Album Folder (optional, e.g. Aida or Innuendo)</label><input type="text" v-model="state.playlistForm.album_folder"></div>
              </div>
              <div class="grid-3">
                <div>
                  <label>Schedule Recurrence (optional)</label>
                  <select v-model="state.playlistForm.recurrence_kind">
                    <option value="">24/7 Always Eligible</option>
                    <option value="daily">Daily</option>
                    <option value="weekly">Weekly / Days of Week</option>
                    <option value="monthly_nth_weekday">Monthly Nth Weekday</option>
                    <option value="monthly_day">Monthly Day</option>
                  </select>
                </div>
                <div><label>Start HH:MM (Station TZ)</label><input type="text" v-model="state.playlistForm.start_time_local" placeholder="18:00"></div>
                <div><label>End HH:MM (Supports Overnight 22:00 -> 02:00)</label><input type="text" v-model="state.playlistForm.end_time_local" placeholder="22:00"></div>
              </div>
              <button class="btn primary" @click="savePlaylist">Save Playlist</button>
            </div>
          </section>

          <!-- 3. STORAGE -> ARTIST -> ALBUM FOLDER & UNIFIED SFTP BULK MANAGEMENT -->
          <section v-if="state.activeTab==='media' && currentStation">
            <div class="card">
              <h2>Unified Bulk SFTP Access (No Separate SFTP User Needed)</h2>
              <p class="muted">
                Connect with your normal Shostakovich email and password (or SSH key) once your user account's
                <strong>Allow file operations via SFTP</strong> toggle is enabled under <em>Users & SFTP Toggle</em>.
                At <code>/</code> you see every station you manage (<code>/{{ currentStation.slug }}/Artist/Album/Track</code>).
              </p>
              <pre class="cmd">sftp -P {{ state.sftpInfo.port || 2022 }} your-email@{{ locationHostname() }}:/{{ currentStation.slug }}/</pre>
              <p class="muted" v-if="state.sftpInfo.host_key">Server Ed25519 Host Key: <code>{{ state.sftpInfo.host_key }}</code></p>
              <div class="row">
                <label class="btn">
                  Browser Folder Upload (Artist/Album)
                  <input type="file" multiple webkitdirectory style="display:none" @change="uploadBrowserFiles">
                </label>
                <button class="btn primary" @click="runLoudnessScan">Run ITU-R BS.1770-4 Loudness & Clip Scan</button>
              </div>
            </div>

            <div class="card" v-if="state.quarantined.length">
              <h3>Flagged & Quarantined Media (DRM / >=2x Clipped Review List)</h3>
              <table>
                <thead><tr><th>Path</th><th>Status</th><th>True Peak</th><th>Clipped Airings</th></tr></thead>
                <tbody>
                  <tr v-for="m in state.quarantined" :key="m.relative_path">
                    <td><code>{{ m.relative_path }}</code></td>
                    <td>
                      <span class="badge danger" v-if="m.is_encrypted">encrypted, cannot play</span>
                      <span class="badge warn" v-else-if="m.clipped_play_count >= 2">quarantined (2/2 plays)</span>
                      <span class="badge warn" v-else>clipped warning</span>
                    </td>
                    <td>{{ m.true_peak_dbfs?.toFixed(1) }} dBTP</td>
                    <td>{{ m.clipped_play_count }} / 2</td>
                  </tr>
                </tbody>
              </table>
            </div>

            <div class="card">
              <h3>Scanned Hierarchy: Storage -> Artist -> Album Folder -> Multi-Disc Tracks ({{ state.catalog.albums.length }} albums)</h3>
              <div v-for="alb in state.catalog.albums" :key="alb.album_key" style="margin-bottom:1rem;padding-bottom:0.75rem;border-bottom:1px solid var(--border)">
                <div class="between">
                  <div>
                    <strong>{{ alb.artist_folder || '(Root)' }}</strong> &rarr; <strong>{{ alb.album_folder }}</strong>
                    <span class="badge" v-if="alb.album_lufs != null">Album {{ alb.album_lufs.toFixed(1) }} LUFS</span>
                  </div>
                  <button class="btn" @click="queueNextUnit(alb.artist_folder, alb.album_folder)">Queue Whole Album Next</button>
                </div>
                <ul class="muted" style="margin:0.4rem 0 0 1.2rem">
                  <li v-for="t in alb.tracks" :key="t.media_id">
                    <code>{{ t.disc_number }}.{{ String(t.track_number).padStart(2,'0') }}</code> {{ t.title }}
                    <span class="badge danger" v-if="t.is_encrypted">encrypted, cannot play</span>
                    <span class="badge warn" v-if="t.is_clipped">clipped ({{ t.clipped_play_count }}/2)</span>
                  </li>
                </ul>
              </div>
            </div>
          </section>

          <!-- 4. OPEN BROADCAST DSP, LIVE DJ & LUA 5.4 -->
          <section v-if="state.activeTab==='dsp' && currentStation">
            <div class="card">
              <h2>Open Broadcast Audio Processor (Stereo Tool Replacement)</h2>
              <div class="grid-2">
                <div>
                  <label>Station DSP Chain</label>
                  <select v-model="currentStation.dsp_preset">
                    <option value="classical">Classical (Static Album-LUFS + 1.33 ms Look-Ahead Brickwall Limiter)</option>
                    <option value="general_radio">General Radio (Phase Rotator + Mono-Bass + Gated AGC + 4-Band M/S)</option>
                    <option value="talk_podcast">Talk / Podcast (Voice Gate + Presence Compressor)</option>
                  </select>
                </div>
                <div><label>Live DJ Equal-Power Crossfade (ms)</label><input type="number" v-model="currentStation.dj_crossfade_ms"></div>
              </div>
              <div class="row" style="margin-bottom:0.9rem">
                <label><input type="checkbox" v-model="currentStation.share_encoders"> Share encoders between streams with identical codec & bitrate</label>
                <label><input type="checkbox" v-model="currentStation.record_live_dj"> Record Live DJ broadcasts to MP3</label>
              </div>
              <button class="btn primary" @click="saveDSP(currentStation)">Apply Broadcast DSP Settings</button>
            </div>

            <div class="card">
              <h3>Live DJ Streamer Accounts (Icecast SOURCE & HTTP PUT)</h3>
              <div class="grid-3">
                <div><label>Username</label><input type="text" v-model="state.djForm.username"></div>
                <div><label>Password (min 8 chars)</label><input type="password" v-model="state.djForm.password"></div>
                <div><label>Public Display Name</label><input type="text" v-model="state.djForm.display_name"></div>
              </div>
              <button class="btn primary" @click="saveDJ">Save DJ Account</button>
              <ul style="margin-top:0.8rem"><li v-for="d in state.djs" :key="d.username"><strong>{{ d.display_name }}</strong> (<code>{{ d.username }}</code>)</li></ul>
            </div>

            <div class="card">
              <h3>Sandboxed Lua 5.4 Scripting Hooks (Liquidsoap Replacement)</h3>
              <div class="grid-2">
                <div>
                  <label>Hook Slot</label>
                  <select v-model="state.luaForm.slot">
                    <option value="top">1. top</option>
                    <option value="pre_playlists">2. pre_playlists</option>
                    <option value="pre_live">3. pre_live</option>
                    <option value="pre_crossfade">4. pre_crossfade</option>
                    <option value="main">5. main</option>
                    <option value="bottom">6. bottom</option>
                  </select>
                </div>
                <div class="row" style="padding-top:1.3rem">
                  <label><input type="checkbox" v-model="state.luaForm.is_enabled"> Enable Hook Slot</label>
                </div>
              </div>
              <label>Lua 5.4 Script (16 MiB cap, 250k instruction budget, os/io/package stripped)</label>
              <textarea v-model="state.luaForm.script_source" placeholder="shostakovich.on_metadata(function(t) return t end)"></textarea>
              <button class="btn primary" @click="saveLua">Validate in Staging VM & Save</button>
            </div>
          </section>

          <!-- 5. USERS & PER-USER SFTP FILE-OPERATIONS TOGGLE -->
          <section v-if="state.activeTab==='users'">
            <div class="card">
              <h2>User Accounts & Per-User SFTP Toggle</h2>
              <p class="muted">
                No separate SFTP accounts required: toggle <strong>Allow file operations via SFTP</strong> per user to grant or revoke
                bulk SFTP access using their normal Shostakovich login (password or optional SSH public key).
              </p>
              <table>
                <thead><tr><th>User</th><th>Role</th><th>SFTP File Operations Toggle</th><th>Attach Optional SSH Public Key</th></tr></thead>
                <tbody>
                  <tr v-for="u in state.users" :key="u.id">
                    <td><strong>{{ u.display_name }}</strong><br><span class="muted">{{ u.email }}</span></td>
                    <td><span class="badge">{{ u.is_platform_admin ? 'Platform Admin' : 'Station User' }}</span></td>
                    <td>
                      <span class="badge" :class="u.can_use_sftp ? 'ok' : ''">{{ u.can_use_sftp ? 'SFTP ENABLED' : 'SFTP OFF' }}</span>
                      <button class="btn" style="margin-left:0.5rem" @click="toggleUserSFTP(u, !u.can_use_sftp)">
                        {{ u.can_use_sftp ? 'Disable SFTP' : 'Enable SFTP' }}
                      </button>
                    </td>
                    <td>
                      <div class="row">
                        <input type="text" style="margin:0;max-width:240px" v-model="state.sshKeyInput[u.email]" placeholder="ssh-ed25519 AAAAC3...">
                        <button class="btn" @click="toggleUserSFTP(u, u.can_use_sftp)">Add Key ({{ u.ssh_key_count }})</button>
                      </div>
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>

            <div class="card">
              <h3>Add User Account</h3>
              <div class="grid-3">
                <div><label>Email</label><input type="email" v-model="state.userForm.email"></div>
                <div><label>Display Name</label><input type="text" v-model="state.userForm.display_name"></div>
                <div><label>Password (min 10 chars)</label><input type="password" v-model="state.userForm.password"></div>
              </div>
              <div class="row" style="margin-bottom:0.8rem">
                <label><input type="checkbox" v-model="state.userForm.is_platform_admin"> Platform Administrator</label>
                <label><input type="checkbox" v-model="state.userForm.can_use_sftp"> Allow file operations via SFTP</label>
              </div>
              <button class="btn primary" @click="createUser">Create User</button>
            </div>
          </section>

          <!-- 6. STORAGE LOCATIONS & FREEBSD ZFS/UFS / LINUX HOST COMMANDS -->
          <section v-if="state.activeTab==='storage'">
            <div class="card">
              <div class="between">
                <h2>Named Storage Locations</h2>
                <button class="btn" @click="verifyMounts">Verify All Mount Sentinels</button>
              </div>
              <table>
                <thead><tr><th>Name</th><th>Purpose</th><th>Backend</th><th>Access</th><th>Health</th><th>Path</th></tr></thead>
                <tbody>
                  <tr v-for="l in state.locations" :key="l.id">
                    <td><strong>{{ l.name }}</strong></td>
                    <td>{{ l.purpose }}</td>
                    <td><code>{{ l.backend_kind }}</code></td>
                    <td><code>{{ l.access_mode }}</code></td>
                    <td><span class="badge" :class="l.health_state==='healthy' ? 'ok' : 'danger'">{{ l.health_state }}</span></td>
                    <td><code>{{ l.local_path }}</code></td>
                  </tr>
                </tbody>
              </table>
            </div>

            <div class="card">
              <h3>Guided Off-Jail / Off-Chroot Host Preparation (FreeBSD ZFS/UFS & Init-Neutral Linux)</h3>
              <div class="grid-3">
                <div>
                  <label>Host Platform</label>
                  <select v-model="state.hostGuideForm.OS">
                    <option value="freebsd_zfs">FreeBSD VNET Jail (ZFS Dataset + nullfs)</option>
                    <option value="freebsd_ufs">FreeBSD VNET Jail (UFS + nullfs)</option>
                    <option value="linux_fs">Linux Chroot (/etc/fstab bind — s6/dinit/OpenRC/systemd)</option>
                  </select>
                </div>
                <div>
                  <label>Library Access Mode</label>
                  <select v-model="state.hostGuideForm.Access">
                    <option value="managed">Managed by Shostakovich (0750/0640)</option>
                    <option value="existing_readonly">Existing Host Library (Read-Only)</option>
                    <option value="existing_shared_rw">Existing Host Library (Shared Group 2775/0664)</option>
                  </select>
                </div>
                <div><label>Jail / Chroot Name</label><input type="text" v-model="state.hostGuideForm.ContainerName"></div>
              </div>
              <div class="grid-3">
                <div><label>Jail / Chroot Root Path</label><input type="text" v-model="state.hostGuideForm.ContainerRoot"></div>
                <div><label>Host Path</label><input type="text" v-model="state.hostGuideForm.HostPath"></div>
                <div><label>ZFS Dataset (FreeBSD ZFS)</label><input type="text" v-model="state.hostGuideForm.ZFSDataset"></div>
              </div>
              <button class="btn primary" @click="generateHostCommands">Generate Host Commands</button>
              <pre class="cmd" v-if="state.renderedHostCmds" style="margin-top:0.9rem">{{ state.renderedHostCmds }}</pre>
            </div>
          </section>

          <!-- 7. OPT-IN ONLINE METADATA SERVICES (ALL OFF BY DEFAULT) -->
          <section v-if="state.activeTab==='metadata'">
            <div class="card">
              <h2>Online Metadata & Artwork Services (All Disabled by Default)</h2>
              <p class="muted">Embedded audio tags and album folder images are always checked locally first without network traffic.</p>
              <div v-for="svc in state.metadataServices" :key="svc.service_key" style="padding:0.9rem 0;border-bottom:1px solid var(--border)">
                <div class="between">
                  <strong>{{ svc.service_key }}</strong>
                  <label><input type="checkbox" v-model="svc.enabled"> Enabled</label>
                </div>
                <div class="grid-2" style="margin-top:0.5rem">
                  <div><label>Endpoint URL</label><input type="text" v-model="svc.endpoint_url"></div>
                  <div v-if="svc.service_key==='musicbrainz'">
                    <label>Required Contact User-Agent</label>
                    <input type="text" v-model="svc.contact_user_agent" placeholder="MyRadio/1.0 (admin@example.net)">
                  </div>
                  <div v-if="svc.service_key==='lastfm'">
                    <label>Write-Only API Key {{ svc.has_encrypted_api_key ? '(stored & redacted)' : '' }}</label>
                    <input type="password" v-model="svc._newKey" placeholder="Enter new Last.fm API key">
                  </div>
                </div>
                <button class="btn primary" @click="updateMetadataSvc(svc)">Save {{ svc.service_key }}</button>
              </div>
            </div>
          </section>
        </main>
      </div>
    </div>
  `,
  methods: {
    locationHostname() {
      return window.location.hostname || "localhost";
    },
  },
};

createApp(App).mount("#app");
