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
        pure_random: false,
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
      cueEditor: {
        open: false,
        relative_path: "",
        title: "",
        waveform: null,
        cue_in_sec: 0,
        cue_out_sec: 0,
        crossfade_ms: 0,
      },
      webdj: {
        live: false,
        showTitle: "Live Studio Broadcast",
        peakLevel: 0,
        _ws: null,
        _ctx: null,
        _stream: null,
      },
      podcastState: {
        config: { is_enabled: false, title: "", description: "", author: "", language: "en", category: "Music" },
        episodes: [],
        recordings: [],
        rss_url: "",
        publishForm: { recording_filename: "", title: "", description: "" },
      },
      queueForm: { artist_folder: "", album_folder: "", track_relative_path: "" },
      mountForm: {
        mount_path: "/radio.mp3",
        display_name: "",
        format: "mp3",
        mp3_encoder: "mp3lame_rs",
        bitrate_kbps: 320,
        is_default: true,
        is_public: false,
      },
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
      const [cat, quar, djs, pod, recs] = await Promise.all([
        api(`/api/v1/stations/${slug}/library`),
        api(`/api/v1/stations/${slug}/quarantined-media`),
        api(`/api/v1/stations/${slug}/djs`),
        api(`/api/v1/stations/${slug}/podcast`),
        api(`/api/v1/stations/${slug}/recordings`),
      ]);
      state.catalog = cat || { albums: [] };
      state.quarantined = quar || [];
      state.djs = djs || [];
      if (pod) {
        state.podcastState.config = pod.config || state.podcastState.config;
        state.podcastState.episodes = pod.episodes || [];
        state.podcastState.rss_url = pod.rss_url || "";
      }
      state.podcastState.recordings = recs || [];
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
            pure_random: !!state.playlistForm.pure_random,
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

    async function openCueEditor(trk) {
      const st = currentStation.value;
      if (!st) return;
      state.cueEditor.open = true;
      state.cueEditor.relative_path = trk.relative_path;
      state.cueEditor.title = trk.title;
      state.cueEditor.waveform = null;
      state.cueEditor.cue_in_sec = trk.cue_in_frames_48k ? Number((trk.cue_in_frames_48k / 48000).toFixed(2)) : 0;
      state.cueEditor.cue_out_sec = trk.cue_out_frames_48k ? Number((trk.cue_out_frames_48k / 48000).toFixed(2)) : 0;
      state.cueEditor.crossfade_ms = trk.crossfade_ms || 0;
      try {
        const wf = await api(`/api/v1/stations/${st.slug}/waveform?path=${encodeURIComponent(trk.relative_path)}`);
        state.cueEditor.waveform = wf;
        if (!state.cueEditor.cue_out_sec && wf.duration_seconds) {
          state.cueEditor.cue_out_sec = Number(wf.duration_seconds.toFixed(2));
        }
      } catch (e) {
        notifyErr(`Waveform preview unavailable (${e.message}); manual cue seconds still editable.`);
      }
    }

    function applySuggestedSilenceTrim() {
      const wf = state.cueEditor.waveform;
      if (!wf) return;
      state.cueEditor.cue_in_sec = Number((wf.suggested_cue_in_frames_48k / 48000).toFixed(3));
      state.cueEditor.cue_out_sec = Number((wf.suggested_cue_out_frames_48k / 48000).toFixed(3));
    }

    async function saveTrackCues() {
      const st = currentStation.value;
      if (!st) return;
      try {
        const cueIn = state.cueEditor.cue_in_sec > 0 ? Math.round(Number(state.cueEditor.cue_in_sec) * 48000) : null;
        const cueOut = state.cueEditor.cue_out_sec > 0 ? Math.round(Number(state.cueEditor.cue_out_sec) * 48000) : null;
        const xfade = state.cueEditor.crossfade_ms > 0 ? Math.round(Number(state.cueEditor.crossfade_ms)) : null;
        await api(`/api/v1/stations/${st.slug}/media-cues`, {
          method: "POST",
          body: JSON.stringify({
            relative_path: state.cueEditor.relative_path,
            cue_in_frames_48k: cueIn,
            cue_out_frames_48k: cueOut,
            crossfade_ms: xfade,
          }),
        });
        state.cueEditor.open = false;
        notifyOk("Saved sample-accurate cue points & crossfade.");
        await refreshStationDetails(st.slug);
      } catch (e) {
        notifyErr(e.message);
      }
    }

    async function toggleWebDJ() {
      const st = currentStation.value;
      if (!st) return;
      if (state.webdj.live) {
        state.webdj._ws?.close();
        state.webdj._stream?.getTracks().forEach((t) => t.stop());
        state.webdj._ctx?.close();
        state.webdj.live = false;
        state.webdj.peakLevel = 0;
        notifyOk("WebDJ signed off cleanly; station crossfading back to scheduled rotation.");
        return;
      }
      try {
        const micStream = await navigator.mediaDevices.getUserMedia({
          audio: { echoCancellation: false, noiseSuppression: false, autoGainControl: false, channelCount: 2 },
        });
        const audioCtx = new AudioContext({ sampleRate: 48000 });
        const source = audioCtx.createMediaStreamSource(micStream);
        const proc = audioCtx.createScriptProcessor(2048, 2, 2);

        const proto = window.location.protocol === "https:" ? "wss:" : "ws:";
        const wsURL = `${proto}//${window.location.host}/api/v1/stations/${st.slug}/webdj?title=${encodeURIComponent(state.webdj.showTitle)}`;
        const ws = new WebSocket(wsURL);
        ws.binaryType = "arraybuffer";

        ws.onopen = () => {
          state.webdj.live = true;
          notifyOk("WebDJ ON AIR (48 kHz stereo PCM -> station broadcast DSP).");
        };
        ws.onclose = () => {
          state.webdj.live = false;
        };

        proc.onaudioprocess = (ev) => {
          if (ws.readyState !== WebSocket.OPEN) return;
          const chL = ev.inputBuffer.getChannelData(0);
          const chR = ev.inputBuffer.numberOfChannels > 1 ? ev.inputBuffer.getChannelData(1) : chL;
          const pcm16 = new Int16Array(chL.length * 2);
          let peak = 0;
          for (let i = 0; i < chL.length; i++) {
            const l = Math.max(-1, Math.min(1, chL[i]));
            const r = Math.max(-1, Math.min(1, chR[i]));
            const a = Math.max(Math.abs(l), Math.abs(r));
            if (a > peak) peak = a;
            pcm16[i * 2] = l < 0 ? l * 0x8000 : l * 0x7fff;
            pcm16[i * 2 + 1] = r < 0 ? r * 0x8000 : r * 0x7fff;
          }
          state.webdj.peakLevel = Math.round(peak * 100);
          ws.send(pcm16.buffer);
        };

        source.connect(proc);
        proc.connect(audioCtx.destination);
        state.webdj._ws = ws;
        state.webdj._ctx = audioCtx;
        state.webdj._stream = micStream;
      } catch (e) {
        notifyErr(`WebDJ microphone/socket error: ${e.message}`);
      }
    }

    async function saveMount() {
      const st = currentStation.value;
      if (!st) return;
      try {
        await api(`/api/v1/stations/${st.slug}/mounts`, {
          method: "POST",
          body: JSON.stringify({
            mount_path: state.mountForm.mount_path,
            display_name: state.mountForm.display_name,
            format: state.mountForm.format,
            mp3_encoder: state.mountForm.format === "mp3" ? state.mountForm.mp3_encoder : "",
            bitrate_kbps: Number(state.mountForm.bitrate_kbps),
            is_default: !!state.mountForm.is_default,
            is_public: !!state.mountForm.is_public,
            enable_autodj: true,
          }),
        });
        notifyOk("Saved stream mount and encoder selection.");
        await refreshAll();
      } catch (e) {
        notifyErr(e.message);
      }
    }

    async function savePodcastConfig() {
      const st = currentStation.value;
      if (!st) return;
      try {
        await api(`/api/v1/stations/${st.slug}/podcast`, {
          method: "POST",
          body: JSON.stringify(state.podcastState.config),
        });
        notifyOk("Updated station RSS 2.0 podcast feed.");
        await refreshStationDetails(st.slug);
      } catch (e) {
        notifyErr(e.message);
      }
    }

    async function publishRecordingEpisode() {
      const st = currentStation.value;
      if (!st) return;
      try {
        await api(`/api/v1/stations/${st.slug}/podcast/episodes`, {
          method: "POST",
          body: JSON.stringify(state.podcastState.publishForm),
        });
        state.podcastState.publishForm = { recording_filename: "", title: "", description: "" };
        notifyOk("Published episode to RSS 2.0 podcast feed.");
        await refreshStationDetails(st.slug);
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
      saveMount,
      saveDJ,
      saveLua,
      generateHostCommands,
      verifyMounts,
      updateMetadataSvc,
      openCueEditor,
      applySuggestedSilenceTrim,
      saveTrackCues,
      toggleWebDJ,
      savePodcastConfig,
      publishRecordingEpisode,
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
          <button :class="{active: state.activeTab==='media'}" @click="state.activeTab='media'">Media, Cues & SFTP</button>
          <button :class="{active: state.activeTab==='dsp'}" @click="state.activeTab='dsp'">DSP, WebDJ & Lua</button>
          <button :class="{active: state.activeTab==='podcasts'}" @click="state.activeTab='podcasts'">Podcasts & Recordings</button>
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
                    <td>
                      <code>{{ p.play_mode }}</code>
                      <span class="badge warn" v-if="p.pure_random">pure random</span>
                      <span class="badge" v-else>deck shuffle</span>
                    </td>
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
              <div class="row" style="margin-bottom:0.8rem">
                <label>
                  <input type="checkbox" v-model="state.playlistForm.pure_random">
                  <strong>Completely random</strong> (memoryless 1/N dice roll — ignore deck cycle &amp; anti-repeat cooldowns)
                </label>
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

            <div class="card" v-if="state.cueEditor.open">
              <div class="between">
                <h3>Visual Waveform &amp; Sample-Accurate Cue Editor: {{ state.cueEditor.title }}</h3>
                <button class="btn" @click="state.cueEditor.open=false">Close</button>
              </div>
              <div v-if="state.cueEditor.waveform" style="margin:0.8rem 0">
                <svg viewBox="0 0 320 70" style="width:100%;height:96px;background:#0a0d12;border:1px solid var(--border);border-radius:6px">
                  <rect v-for="(pk, idx) in state.cueEditor.waveform.peaks" :key="idx"
                        :x="idx * (320 / state.cueEditor.waveform.peaks.length)"
                        :y="35 - pk * 32"
                        :width="Math.max(1.2, 320 / state.cueEditor.waveform.peaks.length - 0.5)"
                        :height="Math.max(1, pk * 64)"
                        fill="#d9a441" />
                </svg>
                <div class="between muted" style="margin-top:0.35rem">
                  <span>Duration: {{ state.cueEditor.waveform.duration_seconds.toFixed(2) }}s ({{ state.cueEditor.waveform.duration_frames_48k }} frames @ 48 kHz)</span>
                  <button class="btn" @click="applySuggestedSilenceTrim">Auto-Trim Leading/Trailing Silence (-54 dBFS)</button>
                </div>
              </div>
              <div class="grid-3">
                <div><label>Cue In (seconds)</label><input type="number" step="0.01" v-model="state.cueEditor.cue_in_sec"></div>
                <div><label>Cue Out (seconds)</label><input type="number" step="0.01" v-model="state.cueEditor.cue_out_sec"></div>
                <div><label>Track-Mode Crossfade (ms, ignored inside Albums)</label><input type="number" v-model="state.cueEditor.crossfade_ms"></div>
              </div>
              <button class="btn primary" @click="saveTrackCues">Save Sample-Accurate Cues</button>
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
                  <li v-for="t in alb.tracks" :key="t.media_id" style="margin-bottom:0.3rem">
                    <code>{{ t.disc_number }}.{{ String(t.track_number).padStart(2,'0') }}</code> {{ t.title }}
                    <span class="badge danger" v-if="t.is_encrypted">encrypted, cannot play</span>
                    <span class="badge warn" v-if="t.is_clipped">clipped ({{ t.clipped_play_count }}/2)</span>
                    <span class="badge ok" v-if="t.cue_in_frames_48k || t.cue_out_frames_48k">cued</span>
                    <button class="btn" style="padding:0.15rem 0.5rem;font-size:0.76rem;margin-left:0.4rem" @click="openCueEditor(t)">Waveform / Cues</button>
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
              <h3>Stream Mounts &amp; Pure-Rust MP3 Encoder Choice</h3>
              <p class="muted">
                Choose per MP3 mount between <code>mp3lame-rs</code> (LAME 3.100 psychoacoustic model — superior tonal clarity &amp; transient control for classical/opera)
                and <code>rusty_mp3</code> (2x faster encode CPU — well-suited for general pop/rock/talk). Ogg Vorbis mounts use <code>oxivorbis</code> (<code>libvorbis 1.3.7</code>).
              </p>
              <table>
                <thead><tr><th>Mount Path</th><th>Display Name</th><th>Codec / Encoder</th><th>Bitrate</th></tr></thead>
                <tbody>
                  <tr v-for="m in currentStation.mounts" :key="m.mount_path">
                    <td><code>{{ m.mount_path }}</code> <span class="badge ok" v-if="m.is_default">default</span></td>
                    <td>{{ m.display_name }}</td>
                    <td>
                      <code>{{ m.format }}</code>
                      <span class="badge ok" v-if="m.format==='mp3' && m.mp3_encoder==='mp3lame_rs'">mp3lame-rs (Classical)</span>
                      <span class="badge" v-else-if="m.format==='mp3'">rusty_mp3 (General/Fast)</span>
                      <span class="badge ok" v-else-if="m.format==='ogg_vorbis'">oxivorbis</span>
                    </td>
                    <td>{{ m.bitrate_kbps }} kbps</td>
                  </tr>
                </tbody>
              </table>
              <div class="grid-3" style="margin-top:0.8rem">
                <div><label>Mount Path</label><input type="text" v-model="state.mountForm.mount_path" placeholder="/classical.mp3"></div>
                <div>
                  <label>Codec</label>
                  <select v-model="state.mountForm.format">
                    <option value="mp3">MP3 (Pure Rust)</option>
                    <option value="ogg_vorbis">Ogg Vorbis (oxivorbis)</option>
                    <option value="aac_lc">AAC-LC (FFmpeg ADTS)</option>
                  </select>
                </div>
                <div>
                  <label>Bitrate</label>
                  <select v-model="state.mountForm.bitrate_kbps">
                    <option :value="320">320 kbps (Max / Classical Reference)</option>
                    <option :value="256">256 kbps (High Fidelity)</option>
                    <option :value="224">224 kbps</option>
                    <option :value="192">192 kbps (Standard Broadcast)</option>
                    <option :value="160">160 kbps</option>
                    <option :value="128">128 kbps (Mobile / Broadband)</option>
                    <option :value="96">96 kbps (Low Bandwidth)</option>
                    <option :value="64">64 kbps (Talk / Voice)</option>
                  </select>
                </div>
              </div>
              <div class="grid-2">
                <div v-if="state.mountForm.format==='mp3'">
                  <label>MP3 Encoder Engine</label>
                  <select v-model="state.mountForm.mp3_encoder">
                    <option value="mp3lame_rs">mp3lame-rs — Classical &amp; Orchestral Reference (libmp3lame 3.100)</option>
                    <option value="rusty_mp3">rusty_mp3 — Fast General Music</option>
                  </select>
                </div>
                <div><label>Display Label (optional)</label><input type="text" v-model="state.mountForm.display_name" placeholder="192 kbps Classical MP3"></div>
              </div>
              <button class="btn primary" @click="saveMount">Add / Update Stream Mount</button>
            </div>

            <div class="card">
              <div class="between">
                <div>
                  <h3>In-Browser Studio WebDJ (48 kHz Stereo WebSocket Direct to Station DSP)</h3>
                  <p class="muted">Broadcast live from your browser microphone with equal-power crossfade takeover and optional MP3 recording.</p>
                </div>
                <span class="badge ok" v-if="state.webdj.live">ON AIR &bull; Peak {{ state.webdj.peakLevel }}%</span>
              </div>
              <div class="grid-2">
                <div><label>Live Program Title</label><input type="text" v-model="state.webdj.showTitle"></div>
                <div class="row" style="padding-top:1.15rem">
                  <button class="btn" :class="state.webdj.live ? 'danger' : 'primary'" @click="toggleWebDJ">
                    {{ state.webdj.live ? 'Sign Off WebDJ' : 'Go Live from Browser (WebDJ)' }}
                  </button>
                </div>
              </div>
            </div>

            <div class="card">
              <h3>Live DJ Streamer Accounts (Desktop Icecast SOURCE &amp; HTTP PUT)</h3>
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

          <!-- 4b. PODCASTS & RECORDED BROADCASTS RSS 2.0 -->
          <section v-if="state.activeTab==='podcasts' && currentStation">
            <div class="card">
              <div class="between">
                <h2>Station Podcast &amp; Recorded-Broadcast RSS 2.0 Feed</h2>
                <a v-if="state.podcastState.rss_url" class="btn" :href="'/' + currentStation.slug + '/podcast.xml'" target="_blank">Open RSS 2.0 XML</a>
              </div>
              <p class="muted">Pure audio syndication served statically by stock <code>nginx</code> at <code>/{{ currentStation.slug }}/podcast.xml</code>.</p>
              <div class="grid-2">
                <div><label>Podcast Title</label><input type="text" v-model="state.podcastState.config.title"></div>
                <div><label>Author / Presenter</label><input type="text" v-model="state.podcastState.config.author"></div>
              </div>
              <label>Description</label>
              <input type="text" v-model="state.podcastState.config.description">
              <div class="row" style="margin-bottom:0.8rem">
                <label><input type="checkbox" v-model="state.podcastState.config.is_enabled"> Enable public RSS 2.0 feed</label>
              </div>
              <button class="btn primary" @click="savePodcastConfig">Save Podcast Feed Settings</button>
            </div>

            <div class="card">
              <h3>Publish Recorded Live Broadcast or Staged Episode</h3>
              <div class="grid-3">
                <div>
                  <label>Recorded Broadcast File</label>
                  <input type="text" v-model="state.podcastState.publishForm.recording_filename" list="rec-files" placeholder="live-1796700000-anne.mp3">
                  <datalist id="rec-files">
                    <option v-for="r in state.podcastState.recordings" :key="r" :value="r"></option>
                  </datalist>
                </div>
                <div><label>Episode Title</label><input type="text" v-model="state.podcastState.publishForm.title"></div>
                <div><label>Notes</label><input type="text" v-model="state.podcastState.publishForm.description"></div>
              </div>
              <button class="btn primary" @click="publishRecordingEpisode">Publish Episode to RSS</button>

              <table v-if="state.podcastState.episodes.length" style="margin-top:1rem">
                <thead><tr><th>Title</th><th>Audio File</th><th>Size</th><th>Published</th></tr></thead>
                <tbody>
                  <tr v-for="ep in state.podcastState.episodes" :key="ep.guid">
                    <td><strong>{{ ep.title }}</strong></td>
                    <td><code>{{ ep.audio_filename }}</code></td>
                    <td>{{ Math.round(ep.file_size_bytes / 1024) }} KiB</td>
                    <td>{{ ep.published_at }}</td>
                  </tr>
                </tbody>
              </table>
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
