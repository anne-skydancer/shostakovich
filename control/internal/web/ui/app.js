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
        id: 0,
        name: "",
        is_enabled: true,
        play_mode: "album_shuffle",
        priority: 20,
        weight: 10,
        inter_album_pause_ms: 2500,
        avoid_same_track_minutes: 180,
        avoid_same_album_minutes: 720,
        avoid_same_artist_minutes: 60,
        avoid_same_composer: false,
        scopes: [],
        track_paths: [],
        schedules: [],
        scopeDraft: { artist_folder: "", album_folder: "", is_exclude: false },
        trackSearch: "",
        scheduleDraft: { recurrence_kind: "weekly", start_time_local: "19:00", end_time_local: "22:00", days_of_week_mask: 127 },
      },
      libraryFilter: {
        query: "",
        artist: "",
        targetFolder: "",
        newFolderPath: "",
        selectedTrackPaths: {},
        assignPlaylistId: 0,
        newPlaylistName: "",
        auditionPath: "",
        auditionTitle: "",
        showSftpHelp: false,
      },
      tagEditor: {
        open: false,
        relative_path: "",
        title: "",
        artist: "",
        album: "",
        composer: "",
        disc_number: 1,
        track_number: 1,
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

    const libraryArtists = computed(() => {
      const set = new Set();
      for (const a of state.catalog.albums || []) {
        if (a.artist_folder) set.add(a.artist_folder);
      }
      return Array.from(set).sort();
    });

    const filteredAlbums = computed(() => {
      const q = (state.libraryFilter.query || "").trim().toLowerCase();
      const art = state.libraryFilter.artist;
      const out = [];
      for (const alb of state.catalog.albums || []) {
        if (art && alb.artist_folder !== art) continue;
        if (!q) {
          out.push(alb);
          continue;
        }
        const albMatch =
          (alb.artist_folder || "").toLowerCase().includes(q) ||
          (alb.album_folder || "").toLowerCase().includes(q) ||
          (alb.artist || "").toLowerCase().includes(q) ||
          (alb.album || "").toLowerCase().includes(q);
        if (albMatch) {
          out.push(alb);
        } else {
          const matchingTracks = (alb.tracks || []).filter(
            (t) =>
              (t.title || "").toLowerCase().includes(q) ||
              (t.artist || "").toLowerCase().includes(q) ||
              (t.composer || "").toLowerCase().includes(q) ||
              (t.relative_path || "").toLowerCase().includes(q)
          );
          if (matchingTracks.length) {
            out.push({ ...alb, tracks: matchingTracks });
          }
        }
      }
      return out;
    });

    const selectedTrackList = computed(() =>
      Object.keys(state.libraryFilter.selectedTrackPaths).filter((k) => state.libraryFilter.selectedTrackPaths[k])
    );

    const pickerCandidateTracks = computed(() => {
      const q = (state.playlistForm.trackSearch || "").trim().toLowerCase();
      const list = [];
      for (const alb of state.catalog.albums || []) {
        for (const t of alb.tracks || []) {
          if (
            !q ||
            (t.title || "").toLowerCase().includes(q) ||
            (t.artist || "").toLowerCase().includes(q) ||
            (alb.album_folder || "").toLowerCase().includes(q) ||
            (t.relative_path || "").toLowerCase().includes(q)
          ) {
            list.push({ ...t, album_label: `${alb.artist_folder || "Root"} / ${alb.album_folder}` });
            if (list.length >= 40) return list;
          }
        }
      }
      return list;
    });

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

    function resetPlaylistForm() {
      Object.assign(state.playlistForm, {
        id: 0,
        name: "",
        is_enabled: true,
        play_mode: "album_shuffle",
        priority: 20,
        weight: 10,
        inter_album_pause_ms: 2500,
        avoid_same_track_minutes: 180,
        avoid_same_album_minutes: 720,
        avoid_same_artist_minutes: 60,
        avoid_same_composer: false,
        scopes: [],
        track_paths: [],
        schedules: [],
        scopeDraft: { artist_folder: "", album_folder: "", is_exclude: false },
        trackSearch: "",
        scheduleDraft: { recurrence_kind: "weekly", start_time_local: "19:00", end_time_local: "22:00", days_of_week_mask: 127 },
      });
    }

    function editPlaylist(p) {
      Object.assign(state.playlistForm, {
        id: p.id,
        name: p.name,
        is_enabled: p.is_enabled !== false,
        play_mode: p.play_mode || "album_shuffle",
        priority: p.priority || 20,
        weight: p.weight || 10,
        inter_album_pause_ms: p.inter_album_pause_ms ?? 2500,
        avoid_same_track_minutes: p.avoid_same_track_minutes ?? 180,
        avoid_same_album_minutes: p.avoid_same_album_minutes ?? 720,
        avoid_same_artist_minutes: p.avoid_same_artist_minutes ?? 60,
        avoid_same_composer: !!p.avoid_same_composer,
        scopes: JSON.parse(JSON.stringify(p.scopes || [])),
        track_paths: [...(p.track_paths || [])],
        schedules: JSON.parse(JSON.stringify(p.schedules || [])),
      });
      notifyOk(`Editing playlist "${p.name}".`);
    }

    function duplicatePlaylist(p) {
      editPlaylist(p);
      state.playlistForm.id = 0;
      state.playlistForm.name = `${p.name} (Copy)`;
    }

    function addScopeDraft() {
      const d = state.playlistForm.scopeDraft;
      if (!d.artist_folder && !d.album_folder) return;
      state.playlistForm.scopes.push({
        artist_folder: d.artist_folder.trim(),
        album_folder: d.album_folder.trim(),
        is_exclude: !!d.is_exclude,
      });
      d.artist_folder = "";
      d.album_folder = "";
      d.is_exclude = false;
    }

    function addCuratedTrack(relPath) {
      if (!relPath || state.playlistForm.track_paths.includes(relPath)) return;
      state.playlistForm.track_paths.push(relPath);
    }

    function moveCuratedTrack(idx, delta) {
      const arr = state.playlistForm.track_paths;
      const target = idx + delta;
      if (target < 0 || target >= arr.length) return;
      const [item] = arr.splice(idx, 1);
      arr.splice(target, 0, item);
    }

    function toggleScheduleDayBit(bit) {
      state.playlistForm.scheduleDraft.days_of_week_mask ^= 1 << bit;
    }

    function addScheduleDraft() {
      const d = state.playlistForm.scheduleDraft;
      if (!d.start_time_local || !d.end_time_local) return;
      state.playlistForm.schedules.push({
        recurrence_kind: d.recurrence_kind || "weekly",
        start_time_local: d.start_time_local,
        end_time_local: d.end_time_local,
        days_of_week_mask: d.days_of_week_mask || 127,
      });
    }

    async function savePlaylist() {
      const st = currentStation.value;
      if (!st) return;
      try {
        if (state.playlistForm.scopeDraft.artist_folder || state.playlistForm.scopeDraft.album_folder) {
          addScopeDraft();
        }
        await api(`/api/v1/stations/${st.slug}/playlists`, {
          method: "POST",
          body: JSON.stringify({
            id: state.playlistForm.id || 0,
            name: state.playlistForm.name,
            is_enabled: state.playlistForm.is_enabled,
            play_mode: state.playlistForm.play_mode,
            priority: Number(state.playlistForm.priority),
            weight: Number(state.playlistForm.weight),
            inter_album_pause_ms: Number(state.playlistForm.inter_album_pause_ms),
            avoid_same_track_minutes: Number(state.playlistForm.avoid_same_track_minutes),
            avoid_same_album_minutes: Number(state.playlistForm.avoid_same_album_minutes),
            avoid_same_artist_minutes: Number(state.playlistForm.avoid_same_artist_minutes),
            avoid_same_composer: !!state.playlistForm.avoid_same_composer,
            scopes: state.playlistForm.scopes,
            track_paths: state.playlistForm.track_paths,
            schedules: state.playlistForm.schedules,
          }),
        });
        notifyOk("Saved playlist (in-progress albums always play to completion).");
        resetPlaylistForm();
        await refreshAll();
      } catch (e) {
        notifyErr(e.message);
      }
    }

    async function togglePlaylistEnabled(p) {
      const st = currentStation.value;
      if (!st) return;
      try {
        await api(`/api/v1/stations/${st.slug}/playlists/toggle`, {
          method: "POST",
          body: JSON.stringify({ id: p.id, is_enabled: !p.is_enabled }),
        });
        await refreshAll();
      } catch (e) {
        notifyErr(e.message);
      }
    }

    async function deletePlaylistById(p) {
      const st = currentStation.value;
      if (!st) return;
      try {
        await api(`/api/v1/stations/${st.slug}/playlists/delete`, {
          method: "POST",
          body: JSON.stringify({ id: p.id }),
        });
        if (state.playlistForm.id === p.id) resetPlaylistForm();
        notifyOk(`Deleted playlist "${p.name}".`);
        await refreshAll();
      } catch (e) {
        notifyErr(e.message);
      }
    }

    function toggleSelectAlbum(alb) {
      const allSelected = (alb.tracks || []).every((t) => state.libraryFilter.selectedTrackPaths[t.relative_path]);
      for (const t of alb.tracks || []) {
        state.libraryFilter.selectedTrackPaths[t.relative_path] = !allSelected;
      }
    }

    async function addAlbumFolderToPlaylist(alb) {
      const st = currentStation.value;
      if (!st) return;
      const pid = Number(state.libraryFilter.assignPlaylistId || st.playlists?.[0]?.id || 0);
      if (!pid) {
        notifyErr("Create or select a target playlist first.");
        return;
      }
      try {
        await api(`/api/v1/stations/${st.slug}/playlists/add-items`, {
          method: "POST",
          body: JSON.stringify({
            playlist_id: pid,
            scopes: [{ artist_folder: alb.artist_folder, album_folder: alb.album_folder }],
          }),
        });
        notifyOk(`Added album folder "${alb.artist_folder}/${alb.album_folder}" to playlist.`);
        await refreshAll();
      } catch (e) {
        notifyErr(e.message);
      }
    }

    async function assignSelectedTracksToPlaylist() {
      const st = currentStation.value;
      if (!st || !selectedTrackList.value.length) return;
      try {
        if (state.libraryFilter.newPlaylistName.trim()) {
          await api(`/api/v1/stations/${st.slug}/playlists`, {
            method: "POST",
            body: JSON.stringify({
              name: state.libraryFilter.newPlaylistName.trim(),
              is_enabled: true,
              play_mode: "track_shuffle",
              priority: 20,
              weight: 10,
              track_paths: selectedTrackList.value,
            }),
          });
          state.libraryFilter.newPlaylistName = "";
        } else {
          const pid = Number(state.libraryFilter.assignPlaylistId || st.playlists?.[0]?.id || 0);
          if (!pid) throw new Error("Choose an existing playlist or enter a new playlist name.");
          await api(`/api/v1/stations/${st.slug}/playlists/add-items`, {
            method: "POST",
            body: JSON.stringify({
              playlist_id: pid,
              track_paths: selectedTrackList.value,
            }),
          });
        }
        state.libraryFilter.selectedTrackPaths = {};
        notifyOk("Assigned selected tracks to playlist.");
        await refreshAll();
      } catch (e) {
        notifyErr(e.message);
      }
    }

    async function createLibraryFolder() {
      const st = currentStation.value;
      const rel = state.libraryFilter.newFolderPath.trim();
      if (!st || !rel) return;
      try {
        await api(`/api/v1/stations/${st.slug}/files/mkdir`, {
          method: "POST",
          body: JSON.stringify({ relative_path: rel }),
        });
        state.libraryFilter.targetFolder = rel;
        state.libraryFilter.newFolderPath = "";
        notifyOk(`Created library folder "${rel}" (set as active upload destination).`);
      } catch (e) {
        notifyErr(e.message);
      }
    }

    function openTagEditor(t) {
      Object.assign(state.tagEditor, {
        open: true,
        relative_path: t.relative_path,
        title: t.title || "",
        artist: t.artist || "",
        album: t.album || "",
        composer: t.composer || "",
        disc_number: t.disc_number || 1,
        track_number: t.track_number || 1,
      });
    }

    async function saveTrackMetadata() {
      const st = currentStation.value;
      if (!st) return;
      try {
        await api(`/api/v1/stations/${st.slug}/media-metadata`, {
          method: "POST",
          body: JSON.stringify({
            relative_path: state.tagEditor.relative_path,
            title: state.tagEditor.title,
            artist: state.tagEditor.artist,
            album: state.tagEditor.album,
            composer: state.tagEditor.composer,
            disc_number: Number(state.tagEditor.disc_number) || 1,
            track_number: Number(state.tagEditor.track_number) || 1,
          }),
        });
        state.tagEditor.open = false;
        notifyOk("Saved track metadata & ordering.");
        await refreshStationDetails(st.slug);
      } catch (e) {
        notifyErr(e.message);
      }
    }

    async function deleteLibraryPath(relPath) {
      const st = currentStation.value;
      if (!st || !relPath) return;
      try {
        await api(`/api/v1/stations/${st.slug}/files/delete`, {
          method: "POST",
          body: JSON.stringify({ relative_path: relPath }),
        });
        notifyOk(`Removed "${relPath}" from station library.`);
        await refreshAll();
      } catch (e) {
        notifyErr(e.message);
      }
    }

    function auditionTrack(t) {
      const st = currentStation.value;
      if (!st) return;
      state.libraryFilter.auditionTitle = `${t.artist || ""} — ${t.title}`;
      state.libraryFilter.auditionPath = `/api/v1/stations/${st.slug}/files/stream?path=${encodeURIComponent(t.relative_path)}`;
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
      const prefix = state.libraryFilter.targetFolder
        ? state.libraryFilter.targetFolder.replace(/^\/+|\/+$/g, "") + "/"
        : "";
      for (const f of ev.target.files) {
        const rel = prefix + (f.webkitRelativePath || f.name);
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
      libraryArtists,
      filteredAlbums,
      selectedTrackList,
      pickerCandidateTracks,
      login,
      createStation,
      refreshStationDetails,
      resetPlaylistForm,
      editPlaylist,
      duplicatePlaylist,
      addScopeDraft,
      addCuratedTrack,
      moveCuratedTrack,
      toggleScheduleDayBit,
      addScheduleDraft,
      savePlaylist,
      togglePlaylistEnabled,
      deletePlaylistById,
      toggleSelectAlbum,
      addAlbumFolderToPlaylist,
      assignSelectedTracksToPlaylist,
      createLibraryFolder,
      openTagEditor,
      saveTrackMetadata,
      deleteLibraryPath,
      auditionTrack,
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
          <span class="badge ok">Broadcast Studio</span>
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
          <button :class="{active: state.activeTab==='media'}" @click="state.activeTab='media'">Media Library</button>
          <button :class="{active: state.activeTab==='playlists'}" @click="state.activeTab='playlists'">Playlists & Scheduling</button>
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

          <!-- 2. PLAYLIST CREATION, CURATION & SCHEDULING -->
          <section v-if="state.activeTab==='playlists' && currentStation">
            <div class="card">
              <div class="between">
                <div>
                  <h2>Playlists on {{ currentStation.name }}</h2>
                  <p class="muted">Started albums always play to completion before switching to a newly scheduled playlist.</p>
                </div>
                <button class="btn primary" @click="resetPlaylistForm">+ New Playlist</button>
              </div>
              <table>
                <thead>
                  <tr><th>Status</th><th>Playlist</th><th>Mode</th><th>Contents</th><th>Priority / Weight</th><th>Actions</th></tr>
                </thead>
                <tbody>
                  <tr v-for="p in currentStation.playlists" :key="p.id">
                    <td>
                      <span class="badge" :class="p.is_enabled !== false ? 'ok' : ''">{{ p.is_enabled !== false ? 'Active' : 'Disabled' }}</span>
                    </td>
                    <td><strong>{{ p.name }}</strong></td>
                    <td>
                      <span v-if="p.play_mode==='album_shuffle'">Random Albums</span>
                      <span v-else-if="p.play_mode==='track_shuffle'">Random Tracks</span>
                      <span v-else-if="p.play_mode==='album_sequential'">Sequential Albums</span>
                      <span v-else>Sequential Tracks</span>
                    </td>
                    <td class="muted">
                      <span v-if="p.scopes?.length">{{ p.scopes.length }} folder rule(s)</span>
                      <span v-if="p.scopes?.length && p.track_paths?.length"> + </span>
                      <span v-if="p.track_paths?.length">{{ p.track_paths.length }} curated track(s)</span>
                      <span v-if="!p.scopes?.length && !p.track_paths?.length">All Library</span>
                    </td>
                    <td>Tier {{ p.priority }} (w={{ p.weight }})</td>
                    <td>
                      <div class="row">
                        <button class="btn" @click="editPlaylist(p)">Edit &amp; Curate</button>
                        <button class="btn" @click="togglePlaylistEnabled(p)">{{ p.is_enabled !== false ? 'Disable' : 'Enable' }}</button>
                        <button class="btn" @click="duplicatePlaylist(p)">Duplicate</button>
                        <button class="btn danger" @click="deletePlaylistById(p)">Delete</button>
                      </div>
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>

            <div class="card">
              <div class="between">
                <h3>{{ state.playlistForm.id ? 'Edit &amp; Curate Playlist: ' + state.playlistForm.name : 'Create New Playlist' }}</h3>
                <button class="btn" v-if="state.playlistForm.id" @click="resetPlaylistForm">Cancel Edit</button>
              </div>
              <div class="grid-3">
                <div><label>Playlist Name</label><input type="text" v-model="state.playlistForm.name" placeholder="All-Verdi Evening Opera"></div>
                <div>
                  <label>Playback Mode</label>
                  <select v-model="state.playlistForm.play_mode">
                    <option value="album_shuffle">Random Albums (Whole Albums, Gapless Sequential Tracks)</option>
                    <option value="track_shuffle">Random Tracks (Individual Tracks)</option>
                    <option value="album_sequential">Sequential Albums</option>
                    <option value="track_sequential">Sequential Tracks (Curated Concert Order)</option>
                  </select>
                </div>
                <div><label>Inter-Album Breathing Pause (ms)</label><input type="number" v-model="state.playlistForm.inter_album_pause_ms"></div>
              </div>
              <div class="grid-3">
                <div><label>Priority Tier (1..100, highest active wins)</label><input type="number" v-model="state.playlistForm.priority"></div>
                <div><label>Equal-Tier Weight (1..100)</label><input type="number" v-model="state.playlistForm.weight"></div>
                <div><label>Artist Cooldown Minutes (0 = Single-Artist Special)</label><input type="number" v-model="state.playlistForm.avoid_same_artist_minutes"></div>
              </div>

              <div style="border-top:1px solid var(--border);padding-top:0.9rem;margin-top:0.4rem">
                <h4>1. Dynamic Folder Rules (Optional — Leave Empty + No Curated Tracks for Whole Library)</h4>
                <div class="grid-3">
                  <div>
                    <label>Artist Folder</label>
                    <input type="text" list="lib-artists-dl" v-model="state.playlistForm.scopeDraft.artist_folder" placeholder="e.g. Verdi">
                    <datalist id="lib-artists-dl"><option v-for="a in libraryArtists" :key="a" :value="a"></option></datalist>
                  </div>
                  <div><label>Album Folder (optional)</label><input type="text" v-model="state.playlistForm.scopeDraft.album_folder" placeholder="e.g. Aida (blank = all albums)"></div>
                  <div class="row" style="padding-top:1.25rem">
                    <label style="margin:0"><input type="checkbox" v-model="state.playlistForm.scopeDraft.is_exclude"> Exclude</label>
                    <button class="btn" @click="addScopeDraft">+ Add Folder Rule</button>
                  </div>
                </div>
                <div class="row" v-if="state.playlistForm.scopes.length" style="margin-bottom:0.8rem">
                  <span class="badge" :class="sc.is_exclude ? 'danger' : 'ok'" v-for="(sc, idx) in state.playlistForm.scopes" :key="idx">
                    {{ sc.is_exclude ? 'Exclude' : 'Include' }}: {{ sc.artist_folder || '*' }}/{{ sc.album_folder || '*' }}
                    <a href="#" style="margin-left:0.4rem" @click.prevent="state.playlistForm.scopes.splice(idx, 1)">&times;</a>
                  </span>
                </div>
              </div>

              <div style="border-top:1px solid var(--border);padding-top:0.9rem;margin-top:0.4rem">
                <h4>2. Curated Tracks from Media Library ({{ state.playlistForm.track_paths.length }} selected)</h4>
                <input type="text" v-model="state.playlistForm.trackSearch" placeholder="Search library tracks to add (artist, album, title)...">
                <div v-if="state.playlistForm.trackSearch && pickerCandidateTracks.length" style="max-height:170px;overflow-y:auto;border:1px solid var(--border);border-radius:6px;padding:0.5rem;margin-bottom:0.8rem">
                  <div class="between" v-for="t in pickerCandidateTracks" :key="t.relative_path" style="padding:0.25rem 0;border-bottom:1px solid var(--border)">
                    <span><strong>{{ t.title }}</strong> <span class="muted">({{ t.album_label }})</span></span>
                    <button class="btn" @click="addCuratedTrack(t.relative_path)">+ Add</button>
                  </div>
                </div>
                <table v-if="state.playlistForm.track_paths.length" style="margin-bottom:0.8rem">
                  <thead><tr><th>#</th><th>Track Path</th><th>Order / Remove</th></tr></thead>
                  <tbody>
                    <tr v-for="(tp, idx) in state.playlistForm.track_paths" :key="tp">
                      <td>{{ idx + 1 }}</td>
                      <td><code>{{ tp }}</code></td>
                      <td>
                        <div class="row">
                          <button class="btn" @click="moveCuratedTrack(idx, -1)">&uarr;</button>
                          <button class="btn" @click="moveCuratedTrack(idx, 1)">&darr;</button>
                          <button class="btn danger" @click="state.playlistForm.track_paths.splice(idx, 1)">&times;</button>
                        </div>
                      </td>
                    </tr>
                  </tbody>
                </table>
              </div>

              <div style="border-top:1px solid var(--border);padding-top:0.9rem;margin-top:0.4rem">
                <h4>3. Schedule Windows (Leave Empty for 24/7 Rotation)</h4>
                <div class="grid-3">
                  <div>
                    <label>Recurrence</label>
                    <select v-model="state.playlistForm.scheduleDraft.recurrence_kind">
                      <option value="daily">Daily</option>
                      <option value="weekly">Weekly</option>
                      <option value="monthly_nth_weekday">Monthly Nth Weekday</option>
                      <option value="monthly_day">Monthly Day</option>
                    </select>
                  </div>
                  <div><label>Start HH:MM (Station TZ)</label><input type="text" v-model="state.playlistForm.scheduleDraft.start_time_local"></div>
                  <div><label>End HH:MM (Overnight 22:00 &rarr; 02:00 OK)</label><input type="text" v-model="state.playlistForm.scheduleDraft.end_time_local"></div>
                </div>
                <div class="row" style="margin-bottom:0.8rem">
                  <button v-for="(dName, bit) in ['Sun','Mon','Tue','Wed','Thu','Fri','Sat']" :key="dName" class="btn"
                          :class="(state.playlistForm.scheduleDraft.days_of_week_mask & (1 << bit)) ? 'primary' : ''"
                          @click="toggleScheduleDayBit(bit)">{{ dName }}</button>
                  <button class="btn" @click="addScheduleDraft">+ Add Schedule Window</button>
                </div>
                <div class="row" v-if="state.playlistForm.schedules.length" style="margin-bottom:0.8rem">
                  <span class="badge ok" v-for="(sr, idx) in state.playlistForm.schedules" :key="idx">
                    {{ sr.recurrence_kind }} {{ sr.start_time_local }}&ndash;{{ sr.end_time_local }}
                    <a href="#" style="margin-left:0.4rem" @click.prevent="state.playlistForm.schedules.splice(idx, 1)">&times;</a>
                  </span>
                </div>
              </div>

              <button class="btn primary" @click="savePlaylist">{{ state.playlistForm.id ? 'Update Playlist' : 'Create Playlist' }}</button>
            </div>
          </section>

          <!-- 3. MEDIA LIBRARY BROWSER, TAG/CUE EDITORS & PLAYLIST ASSIGNMENT -->
          <section v-if="state.activeTab==='media' && currentStation">
            <div class="card">
              <div class="between">
                <div>
                  <h2>Media Library ({{ state.catalog.albums.length }} albums)</h2>
                  <p class="muted">Browse, search, audition, edit tags &amp; sample-accurate cues, upload files/folders, and assign music directly to playlists.</p>
                </div>
                <div class="row">
                  <button class="btn" @click="state.libraryFilter.showSftpHelp = !state.libraryFilter.showSftpHelp">
                    {{ state.libraryFilter.showSftpHelp ? 'Hide Bulk SFTP Info' : 'Bulk SFTP Connection Info' }}
                  </button>
                  <button class="btn primary" @click="runLoudnessScan">Run BS.1770 Loudness Scan</button>
                </div>
              </div>

              <div v-if="state.libraryFilter.showSftpHelp" style="margin:0.8rem 0;padding:0.9rem;border:1px solid var(--border);border-radius:6px">
                <p class="muted" style="margin-top:0">
                  Connect with your normal Shostakovich login once <strong>Allow file operations via SFTP</strong> is enabled under <em>Users &amp; SFTP Toggle</em>:
                </p>
                <pre class="cmd">sftp -P {{ state.sftpInfo.port || 2022 }} your-email@{{ locationHostname() }}:/{{ currentStation.slug }}/</pre>
              </div>

              <div class="grid-3" style="margin-top:0.8rem">
                <div><label>Search Library</label><input type="text" v-model="state.libraryFilter.query" placeholder="Filter by artist, composer, album, or track..."></div>
                <div>
                  <label>Filter by Artist Folder</label>
                  <select v-model="state.libraryFilter.artist">
                    <option value="">All Artists ({{ libraryArtists.length }})</option>
                    <option v-for="a in libraryArtists" :key="a" :value="a">{{ a }}</option>
                  </select>
                </div>
                <div>
                  <label>Create Folder (Artist/Album)</label>
                  <div class="row">
                    <input type="text" style="margin:0;flex:1" v-model="state.libraryFilter.newFolderPath" placeholder="Verdi/Otello">
                    <button class="btn" @click="createLibraryFolder">+ New Folder</button>
                  </div>
                </div>
              </div>

              <div class="row" style="margin-top:0.4rem">
                <label class="btn">
                  Upload Audio Files
                  <input type="file" multiple accept="audio/*,.flac,.wav,.mp3,.ogg,.opus,.m4a,.aac,.wv,.aiff" style="display:none" @change="uploadBrowserFiles">
                </label>
                <label class="btn">
                  Upload Album Folder
                  <input type="file" multiple webkitdirectory style="display:none" @change="uploadBrowserFiles">
                </label>
                <span class="muted" v-if="state.libraryFilter.targetFolder">Upload destination: <code>{{ state.libraryFilter.targetFolder }}/</code></span>
                <select style="width:auto;margin:0;margin-left:auto" v-model="state.libraryFilter.assignPlaylistId">
                  <option :value="0">Target Playlist...</option>
                  <option v-for="p in currentStation.playlists" :key="p.id" :value="p.id">{{ p.name }}</option>
                </select>
              </div>

              <div v-if="selectedTrackList.length" class="alert" style="margin-top:0.9rem;margin-bottom:0">
                <div class="between">
                  <strong>{{ selectedTrackList.length }} track(s) selected</strong>
                  <div class="row">
                    <input type="text" style="width:210px;margin:0" v-model="state.libraryFilter.newPlaylistName" placeholder="Or new playlist name...">
                    <button class="btn primary" @click="assignSelectedTracksToPlaylist">Add Selected to Playlist</button>
                    <button class="btn" @click="state.libraryFilter.selectedTrackPaths={}">Clear</button>
                  </div>
                </div>
              </div>

              <div v-if="state.libraryFilter.auditionPath" style="margin-top:0.9rem;padding:0.7rem;border:1px solid var(--border);border-radius:6px">
                <div class="between">
                  <span><strong>Auditioning:</strong> {{ state.libraryFilter.auditionTitle }}</span>
                  <button class="btn" @click="state.libraryFilter.auditionPath=''">Close Preview</button>
                </div>
                <audio controls autoplay style="width:100%;margin-top:0.5rem" :src="state.libraryFilter.auditionPath"></audio>
              </div>
            </div>

            <div class="card" v-if="state.tagEditor.open">
              <div class="between">
                <h3>Edit Track Metadata &amp; Disc/Track Ordering: <code>{{ state.tagEditor.relative_path }}</code></h3>
                <button class="btn" @click="state.tagEditor.open=false">Close</button>
              </div>
              <div class="grid-3">
                <div><label>Title</label><input type="text" v-model="state.tagEditor.title"></div>
                <div><label>Artist / Performer</label><input type="text" v-model="state.tagEditor.artist"></div>
                <div><label>Composer</label><input type="text" v-model="state.tagEditor.composer"></div>
              </div>
              <div class="grid-3">
                <div><label>Album / Work</label><input type="text" v-model="state.tagEditor.album"></div>
                <div><label>Disc Number</label><input type="number" v-model="state.tagEditor.disc_number"></div>
                <div><label>Track Number</label><input type="number" v-model="state.tagEditor.track_number"></div>
              </div>
              <button class="btn primary" @click="saveTrackMetadata">Save Metadata</button>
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
              <div v-for="alb in filteredAlbums" :key="alb.album_key" style="margin-bottom:1.1rem;padding-bottom:0.85rem;border-bottom:1px solid var(--border)">
                <div class="between">
                  <div>
                    <strong>{{ alb.artist_folder || '(Root)' }}</strong> &rarr; <strong>{{ alb.album_folder }}</strong>
                    <span class="badge" v-if="alb.album_lufs != null">Album {{ alb.album_lufs.toFixed(1) }} LUFS</span>
                  </div>
                  <div class="row">
                    <button class="btn" @click="toggleSelectAlbum(alb)">Select Tracks</button>
                    <button class="btn" @click="addAlbumFolderToPlaylist(alb)">+ Add Album to Playlist</button>
                    <button class="btn" @click="queueNextUnit(alb.artist_folder, alb.album_folder)">Queue Album Next</button>
                  </div>
                </div>
                <table style="margin-top:0.45rem">
                  <tbody>
                    <tr v-for="t in alb.tracks" :key="t.media_id">
                      <td style="width:28px"><input type="checkbox" v-model="state.libraryFilter.selectedTrackPaths[t.relative_path]"></td>
                      <td style="width:60px"><code>{{ t.disc_number }}.{{ String(t.track_number).padStart(2,'0') }}</code></td>
                      <td>
                        <strong>{{ t.title }}</strong>
                        <span class="muted" v-if="t.artist"> &mdash; {{ t.artist }}</span>
                        <span class="badge danger" v-if="t.is_encrypted">encrypted</span>
                        <span class="badge warn" v-if="t.is_clipped">clipped ({{ t.clipped_play_count }}/2)</span>
                        <span class="badge ok" v-if="t.cue_in_frames_48k || t.cue_out_frames_48k">cued</span>
                      </td>
                      <td style="text-align:right">
                        <div class="row" style="justify-content:flex-end">
                          <button class="btn" style="padding:0.15rem 0.5rem;font-size:0.76rem" @click="auditionTrack(t)">&#9654; Preview</button>
                          <button class="btn" style="padding:0.15rem 0.5rem;font-size:0.76rem" @click="openTagEditor(t)">Tags</button>
                          <button class="btn" style="padding:0.15rem 0.5rem;font-size:0.76rem" @click="openCueEditor(t)">Waveform / Cues</button>
                          <button class="btn danger" style="padding:0.15rem 0.5rem;font-size:0.76rem" @click="deleteLibraryPath(t.relative_path)">Delete</button>
                        </div>
                      </td>
                    </tr>
                  </tbody>
                </table>
              </div>
              <p class="muted" v-if="!filteredAlbums.length">No library items match your filter — upload audio files or folders above.</p>
            </div>
          </section>

          <!-- 4. BROADCAST DSP, LIVE DJ & AUTOMATION HOOKS -->
          <section v-if="state.activeTab==='dsp' && currentStation">
            <div class="card">
              <h2>Broadcast Audio Processor</h2>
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
              <h3>Stream Mounts &amp; MP3 Psychoacoustic Profile</h3>
              <p class="muted">
                For MP3 streams, choose between <strong>Classical &amp; Acoustic Reference</strong> (tonality-adaptive masking &amp; short-block transient control for piano, vocals, and orchestra)
                and <strong>General Music / Fast</strong> (low-CPU encoder for pop, rock, and talk).
              </p>
              <table>
                <thead><tr><th>Mount Path</th><th>Display Name</th><th>Format / Profile</th><th>Bitrate</th></tr></thead>
                <tbody>
                  <tr v-for="m in currentStation.mounts" :key="m.mount_path">
                    <td><code>{{ m.mount_path }}</code> <span class="badge ok" v-if="m.is_default">default</span></td>
                    <td>{{ m.display_name }}</td>
                    <td>
                      <span v-if="m.format==='mp3'">MP3</span>
                      <span v-else-if="m.format==='ogg_vorbis'">Ogg Vorbis</span>
                      <span v-else>AAC-LC</span>
                      <span class="badge ok" v-if="m.format==='mp3' && m.mp3_encoder==='mp3lame_rs'">Classical Reference</span>
                      <span class="badge" v-else-if="m.format==='mp3'">General / Fast</span>
                    </td>
                    <td>{{ m.bitrate_kbps }} kbps</td>
                  </tr>
                </tbody>
              </table>
              <div class="grid-3" style="margin-top:0.8rem">
                <div><label>Mount Path</label><input type="text" v-model="state.mountForm.mount_path" placeholder="/classical.mp3"></div>
                <div>
                  <label>Audio Format</label>
                  <select v-model="state.mountForm.format">
                    <option value="mp3">MP3</option>
                    <option value="ogg_vorbis">Ogg Vorbis</option>
                    <option value="aac_lc">AAC-LC</option>
                  </select>
                </div>
                <div>
                  <label>Bitrate</label>
                  <select v-model="state.mountForm.bitrate_kbps">
                    <option :value="320">320 kbps (Max / Archival)</option>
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
                  <label>MP3 Psychoacoustic Profile</label>
                  <select v-model="state.mountForm.mp3_encoder">
                    <option value="mp3lame_rs">Classical &amp; Acoustic Reference (Tonal &amp; Transient Precision)</option>
                    <option value="rusty_mp3">General Music / Fast (Low CPU)</option>
                  </select>
                </div>
                <div><label>Listener Display Label (optional)</label><input type="text" v-model="state.mountForm.display_name" placeholder="320 kbps MP3"></div>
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
              <h3>Station Automation Scripting Hooks (Lua 5.4)</h3>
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
