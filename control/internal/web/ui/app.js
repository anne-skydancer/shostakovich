// SPDX-License-Identifier: GPL-3.0-only
// Clean-room Vue 3 Broadcast Studio SPA served 100% locally (zero external CDNs).

import { createApp, reactive, computed, onMounted } from "/ui/vendor/vue.esm-browser.prod.js";

const App = {
  setup() {
    const state = reactive({
      loading: true,
      unclaimed: false,
      authedUser: null,
      activeTab: "music_files",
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
        source_mode: "library_list", // Strictly Either/Or: "dynamic_folders" | "library_list"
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
        listFilter: "",
        collapsedAlbums: {},
        scheduleDraft: { recurrence_kind: "weekly", start_time_local: "19:00", end_time_local: "22:00", days_of_week_mask: 127 },
      },

      // Dedicated Music Files Explorer state (AzuraCast-style Media > Music Files workflow)
      explorer: {
        currentDir: "",
        search: "",
        uploadMethod: "web", // "web" | "sftp"
        isDragging: false,
        uploading: false,
        uploadPct: 0,
        uploadLabel: "",
        listing: {
          current_dir: "",
          all_folders: [],
          total_files: 0,
          total_bytes: 0,
          folders: [],
          files: [],
        },
        selected: {}, // "dir:<rel>" or "file:<rel>" -> boolean
        showNewFolder: false,
        newFolderName: "",
        showPlaylistPopover: false,
        batchPlaylistsChecked: {},
        batchNewPlaylistName: "",
        showMovePrompt: false,
        moveTargetDir: "",
        showRenamePrompt: false,
        renameOldKey: "",
        renameNewName: "",
        auditionPath: "",
        auditionTitle: "",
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

    const breadcrumbs = computed(() =>
      state.explorer.currentDir ? state.explorer.currentDir.split("/").filter(Boolean) : []
    );

    const selectedKeys = computed(() =>
      Object.keys(state.explorer.selected).filter((k) => state.explorer.selected[k])
    );

    const allVisibleSelected = computed(() => {
      const fds = state.explorer.listing.folders || [];
      const fls = state.explorer.listing.files || [];
      const total = fds.length + fls.length;
      if (total === 0) return false;
      return (
        fds.every((fd) => state.explorer.selected["dir:" + fd.relative_path]) &&
        fls.every((fl) => state.explorer.selected["file:" + fl.relative_path])
      );
    });

    const playlistCatalogAlbums = computed(() => {
      const q = (state.playlistForm.listFilter || "").trim().toLowerCase();
      return (state.catalog.albums || []).filter((alb) => {
        if (!q) return true;
        return (
          (alb.artist_folder || "").toLowerCase().includes(q) ||
          (alb.album_folder || "").toLowerCase().includes(q) ||
          (alb.artist || "").toLowerCase().includes(q) ||
          (alb.album_title || "").toLowerCase().includes(q) ||
          (alb.tracks || []).some(
            (t) =>
              (t.title || "").toLowerCase().includes(q) ||
              (t.relative_path || "").toLowerCase().includes(q)
          )
        );
      });
    });

    const totalCatalogTracksCount = computed(() => {
      let n = 0;
      for (const alb of state.catalog.albums || []) n += (alb.tracks || []).length;
      return n;
    });

    const allDynamicFolders = computed(() => {
      const set = new Set(state.explorer.listing.all_folders || []);
      for (const alb of state.catalog.albums || []) {
        if (alb.artist_folder) set.add(alb.artist_folder);
        if (alb.artist_folder && alb.album_folder) set.add(`${alb.artist_folder}/${alb.album_folder}`);
      }
      return Array.from(set).sort((a, b) => a.localeCompare(b));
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

    async function refreshExplorerListing(slug) {
      const targetSlug = slug || state.selectedSlug;
      if (!targetSlug) return;
      const dirParam = encodeURIComponent(state.explorer.currentDir || "");
      const qParam = encodeURIComponent((state.explorer.search || "").trim());
      state.explorer.listing = await api(
        `/api/v1/stations/${targetSlug}/files/browse?dir=${dirParam}&q=${qParam}`
      );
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
      await refreshExplorerListing(slug);
    }

    async function onSwitchStation() {
      state.explorer.currentDir = "";
      state.explorer.search = "";
      state.explorer.selected = {};
      await refreshStationDetails(state.selectedSlug);
    }

    async function navigateDir(relDir) {
      state.explorer.currentDir = relDir || "";
      state.explorer.search = "";
      state.explorer.selected = {};
      state.explorer.showPlaylistPopover = false;
      await refreshExplorerListing();
    }

    async function navigateBreadcrumbIndex(idx) {
      const target = breadcrumbs.value.slice(0, idx + 1).join("/");
      await navigateDir(target);
    }

    async function navigateUp() {
      const cur = state.explorer.currentDir;
      if (!cur) return;
      const last = cur.lastIndexOf("/");
      await navigateDir(last >= 0 ? cur.slice(0, last) : "");
    }

    let searchTimer = null;
    function onExplorerSearchInput() {
      clearTimeout(searchTimer);
      searchTimer = setTimeout(() => {
        refreshExplorerListing();
      }, 150);
    }

    function toggleSelectAllVisible(ev) {
      const checked = !!ev.target.checked;
      for (const fd of state.explorer.listing.folders || []) {
        state.explorer.selected["dir:" + fd.relative_path] = checked;
      }
      for (const fl of state.explorer.listing.files || []) {
        state.explorer.selected["file:" + fl.relative_path] = checked;
      }
    }

    function playlistsForTrack(relPath) {
      const st = currentStation.value;
      if (!st || !st.playlists) return [];
      const low = (relPath || "").toLowerCase();
      const segs = (relPath || "").split("/");
      const artistFolder = (segs[0] || "").toLowerCase();
      const albumFolder = (segs.length > 2 ? segs[1] : "").toLowerCase();
      const out = [];
      for (const pl of st.playlists) {
        let hit = false;
        if ((pl.track_paths || []).some((tp) => tp.toLowerCase() === low)) {
          hit = true;
        }
        if (!hit && (pl.scopes || []).length > 0) {
          let inc = false;
          let exc = false;
          for (const sc of pl.scopes) {
            const scA = (sc.artist_folder || "").toLowerCase();
            const scB = (sc.album_folder || "").toLowerCase();
            if ((!scA || scA === artistFolder) && (!scB || scB === albumFolder)) {
              if (sc.is_exclude) exc = true;
              else inc = true;
            }
          }
          if (inc && !exc) hit = true;
        }
        if (hit) out.push(pl);
      }
      return out;
    }

    function playlistsForFolder(folderRel) {
      const st = currentStation.value;
      if (!st || !st.playlists) return [];
      const segs = (folderRel || "").split("/");
      const artistFolder = (segs[0] || "").toLowerCase();
      const albumFolder = (segs[1] || "").toLowerCase();
      const out = [];
      for (const pl of st.playlists) {
        for (const sc of pl.scopes || []) {
          if (sc.is_exclude) continue;
          const scA = (sc.artist_folder || "").toLowerCase();
          const scB = (sc.album_folder || "").toLowerCase();
          if (scA === artistFolder && (!scB || (albumFolder && scB === albumFolder))) {
            out.push(pl);
            break;
          }
        }
      }
      return out;
    }

    function formatBytes(bytes) {
      const b = Number(bytes || 0);
      if (b >= 1073741824) return `${(b / 1073741824).toFixed(2)} GB`;
      if (b >= 1048576) return `${(b / 1048576).toFixed(1)} MB`;
      if (b >= 1024) return `${Math.round(b / 1024)} KB`;
      return `${b} B`;
    }

    async function uploadFileList(fileList) {
      const st = currentStation.value;
      if (!st || !fileList?.length) return;
      const fd = new FormData();
      const prefix = state.explorer.currentDir
        ? state.explorer.currentDir.replace(/^\/+|\/+$/g, "") + "/"
        : "";
      for (const f of fileList) {
        const rel = prefix + (f.webkitRelativePath || f.name);
        fd.append("files", f, rel);
        fd.append("paths", rel);
      }
      state.explorer.uploading = true;
      state.explorer.uploadPct = 5;
      state.explorer.uploadLabel = `Uploading ${fileList.length} file(s) into /${state.explorer.currentDir || ""}...`;

      try {
        const data = await new Promise((resolve, reject) => {
          const xhr = new XMLHttpRequest();
          xhr.open("POST", `/api/v1/stations/${st.slug}/files/upload`);
          xhr.upload.onprogress = (ev) => {
            if (ev.lengthComputable) {
              state.explorer.uploadPct = Math.min(98, Math.round((ev.loaded / ev.total) * 100));
            }
          };
          xhr.onload = () => {
            let parsed = {};
            try {
              parsed = JSON.parse(xhr.responseText || "{}");
            } catch (_) {}
            if (xhr.status >= 200 && xhr.status < 300) resolve(parsed);
            else reject(new Error(parsed.error || `HTTP ${xhr.status}`));
          };
          xhr.onerror = () => reject(new Error("Network error during upload"));
          xhr.send(fd);
        });
        state.explorer.uploadPct = 100;
        notifyOk(`Uploaded ${data.uploaded_count} file(s) into /${state.explorer.currentDir || ""}.`);
        await refreshStationDetails(st.slug);
      } catch (e) {
        notifyErr(e.message);
      } finally {
        state.explorer.uploading = false;
        state.explorer.uploadPct = 0;
      }
    }

    async function uploadBrowserFiles(ev) {
      await uploadFileList(ev.target.files);
      ev.target.value = "";
    }

    async function handleDropFiles(ev) {
      ev.preventDefault();
      state.explorer.isDragging = false;
      if (ev.dataTransfer?.files?.length) {
        await uploadFileList(ev.dataTransfer.files);
      }
    }

    async function createExplorerFolder() {
      const st = currentStation.value;
      const raw = (state.explorer.newFolderName || "").trim().replace(/\\/g, "/").replace(/^\/+|\/+$/g, "");
      if (!st || !raw) return;
      const fullRel = state.explorer.currentDir ? `${state.explorer.currentDir}/${raw}` : raw;
      try {
        await api(`/api/v1/stations/${st.slug}/files/mkdir`, {
          method: "POST",
          body: JSON.stringify({ relative_path: fullRel }),
        });
        state.explorer.showNewFolder = false;
        state.explorer.newFolderName = "";
        notifyOk(`Created folder "/${fullRel}".`);
        await refreshExplorerListing(st.slug);
      } catch (e) {
        notifyErr(e.message);
      }
    }

    function toggleBatchPlaylistPopover() {
      const st = currentStation.value;
      state.explorer.showPlaylistPopover = !state.explorer.showPlaylistPopover;
      if (state.explorer.showPlaylistPopover && st?.playlists) {
        const checked = {};
        for (const pl of st.playlists) checked[pl.id] = false;
        state.explorer.batchPlaylistsChecked = checked;
      }
    }

    async function applyBatchPlaylistAssignment() {
      const st = currentStation.value;
      const keys = selectedKeys.value;
      if (!st || !keys.length) return;

      const scopes = [];
      const tracks = [];
      for (const k of keys) {
        if (k.startsWith("dir:")) {
          const relDir = k.slice(4);
          const parts = relDir.split("/");
          scopes.push({
            artist_folder: parts[0] || "",
            album_folder: parts.slice(1).join("/"),
            is_exclude: false,
          });
        } else if (k.startsWith("file:")) {
          tracks.push(k.slice(5));
        }
      }

      const targetIds = (st.playlists || [])
        .filter((pl) => state.explorer.batchPlaylistsChecked[pl.id])
        .map((pl) => pl.id);
      const newName = (state.explorer.batchNewPlaylistName || "").trim();

      if (!targetIds.length && !newName) {
        notifyErr("Select at least one playlist or enter a new playlist name.");
        return;
      }

      try {
        if (newName) {
          await api(`/api/v1/stations/${st.slug}/playlists`, {
            method: "POST",
            body: JSON.stringify({
              name: newName,
              is_enabled: true,
              play_mode: st.dsp_preset === "classical" ? "album_shuffle" : "track_shuffle",
              priority: 20,
              weight: 10,
              scopes,
              track_paths: tracks,
            }),
          });
        }
        for (const pid of targetIds) {
          await api(`/api/v1/stations/${st.slug}/playlists/add-items`, {
            method: "POST",
            body: JSON.stringify({
              playlist_id: pid,
              scopes,
              track_paths: tracks,
            }),
          });
        }
        state.explorer.showPlaylistPopover = false;
        state.explorer.batchNewPlaylistName = "";
        state.explorer.selected = {};
        notifyOk(`Assigned ${keys.length} item(s) to playlist(s).`);
        await refreshAll();
      } catch (e) {
        notifyErr(e.message);
      }
    }

    function openMoveSelected() {
      state.explorer.moveTargetDir = state.explorer.currentDir;
      state.explorer.showMovePrompt = true;
    }

    async function confirmMoveSelected() {
      const st = currentStation.value;
      const keys = selectedKeys.value;
      if (!st || !keys.length) return;
      const dest = (state.explorer.moveTargetDir || "").replace(/^\/+|\/+$/g, "");
      try {
        for (const k of keys) {
          const oldRel = k.replace(/^(dir|file):/, "");
          const base = oldRel.split("/").pop();
          const newRel = dest ? `${dest}/${base}` : base;
          if (newRel !== oldRel) {
            await api(`/api/v1/stations/${st.slug}/files/rename`, {
              method: "POST",
              body: JSON.stringify({ old_path: oldRel, new_path: newRel }),
            });
          }
        }
        state.explorer.showMovePrompt = false;
        state.explorer.selected = {};
        notifyOk(`Moved ${keys.length} item(s) into "/${dest}".`);
        await refreshAll();
      } catch (e) {
        notifyErr(e.message);
      }
    }

    function openRenamePrompt(key, currentName) {
      state.explorer.renameOldKey = key;
      state.explorer.renameNewName = currentName;
      state.explorer.showRenamePrompt = true;
    }

    async function confirmRenamePrompt() {
      const st = currentStation.value;
      const oldRel = state.explorer.renameOldKey.replace(/^(dir|file):/, "");
      const cleanName = (state.explorer.renameNewName || "").trim().replace(/\//g, "");
      if (!st || !oldRel || !cleanName) return;
      const idx = oldRel.lastIndexOf("/");
      const parent = idx >= 0 ? oldRel.slice(0, idx) : "";
      const newRel = parent ? `${parent}/${cleanName}` : cleanName;
      try {
        await api(`/api/v1/stations/${st.slug}/files/rename`, {
          method: "POST",
          body: JSON.stringify({ old_path: oldRel, new_path: newRel }),
        });
        state.explorer.showRenamePrompt = false;
        notifyOk(`Renamed to "${cleanName}".`);
        await refreshAll();
      } catch (e) {
        notifyErr(e.message);
      }
    }

    async function batchQueueSelected() {
      const st = currentStation.value;
      const keys = selectedKeys.value;
      if (!st || !keys.length) return;
      try {
        for (const k of keys) {
          if (k.startsWith("file:")) {
            await api(`/api/v1/stations/${st.slug}/queue-next`, {
              method: "POST",
              body: JSON.stringify({ track_relative_path: k.slice(5) }),
            });
          } else if (k.startsWith("dir:")) {
            const parts = k.slice(4).split("/");
            await api(`/api/v1/stations/${st.slug}/queue-next`, {
              method: "POST",
              body: JSON.stringify({ artist_folder: parts[0] || "", album_folder: parts[1] || "" }),
            });
          }
        }
        state.explorer.selected = {};
        notifyOk(`Queued ${keys.length} item(s) after active Broadcast Unit completes.`);
      } catch (e) {
        notifyErr(e.message);
      }
    }

    async function batchDeleteSelected() {
      const st = currentStation.value;
      const keys = selectedKeys.value;
      if (!st || !keys.length) return;
      try {
        for (const k of keys) {
          const rel = k.replace(/^(dir|file):/, "");
          await api(`/api/v1/stations/${st.slug}/files/delete`, {
            method: "POST",
            body: JSON.stringify({ relative_path: rel }),
          });
        }
        state.explorer.selected = {};
        notifyOk(`Deleted ${keys.length} item(s) from station storage.`);
        await refreshAll();
      } catch (e) {
        notifyErr(e.message);
      }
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
        state.activeTab = "music_files";
        notifyOk(`Created station "${st.name}" — upload your music files below via Web Browser or SFTP.`);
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
        source_mode: "library_list",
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
        listFilter: "",
        collapsedAlbums: {},
        scheduleDraft: { recurrence_kind: "weekly", start_time_local: "19:00", end_time_local: "22:00", days_of_week_mask: 127 },
      });
    }

    function editPlaylist(p) {
      const isTrackList = (p.track_paths?.length || 0) > 0 && !(p.scopes?.length);
      Object.assign(state.playlistForm, {
        id: p.id,
        name: p.name,
        is_enabled: p.is_enabled !== false,
        play_mode: p.play_mode || "album_shuffle",
        source_mode: isTrackList ? "library_list" : "dynamic_folders",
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
        listFilter: "",
        collapsedAlbums: {},
      });
      notifyOk(`Editing playlist "${p.name}".`);
    }

    function duplicatePlaylist(p) {
      editPlaylist(p);
      state.playlistForm.id = 0;
      state.playlistForm.name = `${p.name} (Copy)`;
    }

    function isDynamicFolderChecked(fd) {
      const parts = fd.split("/");
      const af = parts[0] || "";
      const bf = parts.slice(1).join("/");
      return state.playlistForm.scopes.some(
        (s) => !s.is_exclude && s.artist_folder === af && (s.album_folder || "") === bf
      );
    }

    function isDynamicFolderCoveredByParent(fd) {
      const parts = fd.split("/");
      if (parts.length < 2) return false;
      const af = parts[0] || "";
      return state.playlistForm.scopes.some(
        (s) => !s.is_exclude && s.artist_folder === af && !s.album_folder
      );
    }

    function toggleDynamicFolderScope(fd, ev) {
      const checked = !!ev.target.checked;
      const parts = fd.split("/");
      const af = parts[0] || "";
      const bf = parts.slice(1).join("/");
      const idx = state.playlistForm.scopes.findIndex(
        (s) => !s.is_exclude && s.artist_folder === af && (s.album_folder || "") === bf
      );
      if (checked && idx < 0) {
        if (!bf) {
          state.playlistForm.scopes = state.playlistForm.scopes.filter((s) => s.artist_folder !== af);
        }
        state.playlistForm.scopes.push({ artist_folder: af, album_folder: bf, is_exclude: false });
      } else if (!checked && idx >= 0) {
        state.playlistForm.scopes.splice(idx, 1);
      }
    }

    function albumCheckedTrackCount(alb) {
      return (alb.tracks || []).filter((t) => state.playlistForm.track_paths.includes(t.relative_path)).length;
    }

    function isWholeAlbumChecked(alb) {
      const trks = alb.tracks || [];
      return trks.length > 0 && albumCheckedTrackCount(alb) === trks.length;
    }

    function toggleWholeAlbumInPlaylist(alb, ev) {
      const checked = !!ev.target.checked;
      for (const t of alb.tracks || []) {
        const idx = state.playlistForm.track_paths.indexOf(t.relative_path);
        if (checked && idx < 0) state.playlistForm.track_paths.push(t.relative_path);
        else if (!checked && idx >= 0) state.playlistForm.track_paths.splice(idx, 1);
      }
    }

    function toggleSingleTrackInPlaylist(relPath, ev) {
      const checked = !!ev.target.checked;
      const idx = state.playlistForm.track_paths.indexOf(relPath);
      if (checked && idx < 0) state.playlistForm.track_paths.push(relPath);
      else if (!checked && idx >= 0) state.playlistForm.track_paths.splice(idx, 1);
    }

    function checkAllLibraryTracks(checked) {
      if (!checked) {
        state.playlistForm.track_paths = [];
        return;
      }
      const all = [];
      for (const alb of state.catalog.albums || []) {
        for (const t of alb.tracks || []) all.push(t.relative_path);
      }
      state.playlistForm.track_paths = all;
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
      if (state.playlistForm.source_mode === "library_list" && state.playlistForm.track_paths.length === 0) {
        notifyErr("Check at least one album or track in the Library Selection List (or switch to Dynamic Folders).");
        return;
      }
      try {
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
            scopes: state.playlistForm.source_mode === "dynamic_folders" ? state.playlistForm.scopes : [],
            track_paths: state.playlistForm.source_mode === "library_list" ? state.playlistForm.track_paths : [],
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
      state.explorer.auditionTitle = `${t.artist || ""} — ${t.title}`;
      state.explorer.auditionPath = `/api/v1/stations/${st.slug}/files/stream?path=${encodeURIComponent(t.relative_path)}`;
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

    async function runLoudnessScan() {
      const st = currentStation.value;
      if (!st) return;
      try {
        const res = await api(`/api/v1/stations/${st.slug}/analyze`, { method: "POST", body: "{}" });
        notifyOk(`Rescan complete: ${res.tracks_analyzed} tracks (${res.clipped_tracks} clipped, ${res.encrypted_drm} DRM).`);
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
        notifyOk(`Updated SFTP upload permission for ${u.email} -> ${enabled ? "ENABLED" : "DISABLED"}.`);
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
        notifyOk("Updated broadcast DSP & encoder-sharing settings.");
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
        notifyOk(`Validated and saved automation script slot [${state.luaForm.slot}].`);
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
        notifyOk("Saved stream mount and psychoacoustic profile.");
        await refreshAll();
      } catch (e) {
        notifyErr(e.message);
      }
    }

    function hasHLSBitrate(st, kbps) {
      return (st?.hls_variants || []).some((v) => Number(v.bitrate_kbps) === kbps);
    }

    async function saveHLSSettings(st, nextEnable, toggleKbps) {
      if (!st) return;
      const enable = nextEnable !== undefined ? !!nextEnable : !!st.enable_hls;
      let bitrates = (st.hls_variants || []).map((v) => Number(v.bitrate_kbps)).filter(Boolean);
      if (!bitrates.length) bitrates = [128];
      if (toggleKbps) {
        if (bitrates.includes(toggleKbps)) {
          if (bitrates.length > 1) bitrates = bitrates.filter((b) => b !== toggleKbps);
        } else {
          bitrates.push(toggleKbps);
        }
      }
      try {
        await api(`/api/v1/stations/${st.slug}/hls`, {
          method: "POST",
          body: JSON.stringify({
            enable_hls: enable,
            hls_segment_length_sec: Number(st.hls_segment_length_sec) || 4,
            bitrates_kbps: bitrates,
          }),
        });
        notifyOk(`${enable ? "Enabled" : "Disabled"} HTTP Live Streaming (HLS) for ${st.name}.`);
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
      breadcrumbs,
      selectedKeys,
      allVisibleSelected,
      playlistCatalogAlbums,
      totalCatalogTracksCount,
      allDynamicFolders,
      login,
      createStation,
      onSwitchStation,
      refreshStationDetails,
      navigateDir,
      navigateBreadcrumbIndex,
      navigateUp,
      onExplorerSearchInput,
      toggleSelectAllVisible,
      playlistsForTrack,
      playlistsForFolder,
      formatBytes,
      uploadBrowserFiles,
      handleDropFiles,
      createExplorerFolder,
      toggleBatchPlaylistPopover,
      applyBatchPlaylistAssignment,
      openMoveSelected,
      confirmMoveSelected,
      openRenamePrompt,
      confirmRenamePrompt,
      batchQueueSelected,
      batchDeleteSelected,
      resetPlaylistForm,
      editPlaylist,
      duplicatePlaylist,
      isDynamicFolderChecked,
      isDynamicFolderCoveredByParent,
      toggleDynamicFolderScope,
      albumCheckedTrackCount,
      isWholeAlbumChecked,
      toggleWholeAlbumInPlaylist,
      toggleSingleTrackInPlaylist,
      checkAllLibraryTracks,
      moveCuratedTrack,
      toggleScheduleDayBit,
      addScheduleDraft,
      savePlaylist,
      togglePlaylistEnabled,
      deletePlaylistById,
      openTagEditor,
      saveTrackMetadata,
      deleteLibraryPath,
      auditionTrack,
      skipAction,
      runLoudnessScan,
      toggleUserSFTP,
      createUser,
      saveDSP,
      saveMount,
      hasHLSBitrate,
      saveHLSSettings,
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
          <span class="badge ok">Station Dashboard</span>
        </div>
        <div class="row" v-if="state.authedUser && state.stations.length">
          <span class="muted">Manage Station:</span>
          <select style="width:auto;margin:0" v-model="state.selectedSlug" @change="onSwitchStation">
            <option v-for="s in state.stations" :key="s.slug" :value="s.slug">{{ s.name }} ({{ s.slug }})</option>
          </select>
          <a v-if="currentStation" class="btn" :href="'/public/' + currentStation.slug" target="_blank">Public Radio Player</a>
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
        <!-- Grouped Station Sidebar with Dedicated Media Section -->
        <nav class="nav">
          <div class="nav-group">
            <div class="nav-group-title">Station</div>
            <button :class="{active: state.activeTab==='stations'}" @click="state.activeTab='stations'">
              <span>Station Overview</span>
            </button>
          </div>

          <div class="nav-group">
            <div class="nav-group-title">Media</div>
            <button :class="{active: state.activeTab==='music_files'}" @click="state.activeTab='music_files'">
              <span>Music Files</span>
              <span class="badge" v-if="currentStation">{{ state.explorer.listing.total_files }}</span>
            </button>
            <button :class="{active: state.activeTab==='playlists'}" @click="state.activeTab='playlists'">
              <span>Playlists</span>
              <span class="badge" v-if="currentStation">{{ currentStation.playlists?.length || 0 }}</span>
            </button>
            <button :class="{active: state.activeTab==='sftp_upload'}" @click="state.activeTab='sftp_upload'">
              <span>SFTP Upload</span>
            </button>
          </div>

          <div class="nav-group">
            <div class="nav-group-title">Broadcasting</div>
            <button :class="{active: state.activeTab==='streams_dsp'}" @click="state.activeTab='streams_dsp'">
              <span>Streams &amp; Audio DSP</span>
            </button>
            <button :class="{active: state.activeTab==='webdj'}" @click="state.activeTab='webdj'">
              <span>Live DJ &amp; WebDJ</span>
            </button>
            <button :class="{active: state.activeTab==='podcasts'}" @click="state.activeTab='podcasts'">
              <span>Podcasts</span>
            </button>
          </div>

          <div class="nav-group">
            <div class="nav-group-title">Administration</div>
            <button :class="{active: state.activeTab==='storage'}" @click="state.activeTab='storage'">
              <span>Storage &amp; Host Mounts</span>
            </button>
            <button :class="{active: state.activeTab==='users_meta'}" @click="state.activeTab='users_meta'">
              <span>Users &amp; Metadata</span>
            </button>
          </div>
        </nav>

        <main class="main">
          <div v-if="state.flashError" class="alert error">{{ state.flashError }}</div>
          <div v-if="state.flashSuccess" class="alert success">{{ state.flashSuccess }}</div>

          <!-- 1. STATION OVERVIEW -->
          <section v-if="state.activeTab==='stations'">
            <div class="card" v-if="currentStation">
              <div class="between">
                <div>
                  <h2>{{ currentStation.name }} <span class="badge ok">ON AIR</span></h2>
                  <p class="muted">Portless plain-HTTP &amp; HTTPS stream URLs:</p>
                </div>
                <div class="row">
                  <button class="btn" @click="skipAction('skip-track')">Skip Track</button>
                  <button class="btn danger" @click="skipAction('skip-album')">Skip Whole Album</button>
                </div>
              </div>
              <ul>
                <li v-for="u in currentStation.stream_urls_http" :key="u"><code>{{ u }}</code> (HTTP :80 direct)</li>
                <li v-for="u in currentStation.stream_urls_https" :key="u"><code>{{ u }}</code> (HTTPS :443)</li>
              </ul>
              <div class="grid-3" style="margin-top:1rem">
                <button class="btn primary" @click="state.activeTab='music_files'">Manage Music Files ({{ state.explorer.listing.total_files }}) &rarr;</button>
                <button class="btn" @click="state.activeTab='playlists'">Manage Playlists ({{ currentStation.playlists?.length || 0 }}) &rarr;</button>
                <button class="btn" @click="state.activeTab='sftp_upload'">SFTP Bulk Upload (Port {{ state.sftpInfo.port || 2022 }}) &rarr;</button>
              </div>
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
                  <label>Broadcast DSP Preset</label>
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

          <!-- 2. DEDICATED MEDIA > MUSIC FILES PANEL -->
          <section v-if="state.activeTab==='music_files' && currentStation">
            <div class="card">
              <div class="between">
                <div>
                  <div class="muted" style="font-size:0.76rem;text-transform:uppercase;letter-spacing:0.06em;font-weight:700">Media &rsaquo; Music Files</div>
                  <h2 style="margin-bottom:0.2rem">Music Files &mdash; {{ currentStation.name }}</h2>
                  <p class="muted" style="margin:0">
                    Upload audio files directly through your web browser or via bulk SFTP, organize folders, edit metadata &amp; cues, and assign tracks or folders to playlists.
                  </p>
                </div>
                <div class="row">
                  <button class="btn" @click="runLoudnessScan">Rescan Media</button>
                  <button class="btn" @click="state.activeTab='playlists'">Playlists ({{ currentStation.playlists?.length || 0 }}) &rarr;</button>
                </div>
              </div>

              <!-- Storage Summary Bar -->
              <div style="margin-top:0.9rem;padding:0.75rem 0.9rem;background:var(--bg);border:1px solid var(--border);border-radius:6px">
                <div class="between">
                  <strong>Station Media Library</strong>
                  <span class="muted"><code>{{ state.explorer.listing.total_files }}</code> audio file(s) &bull; <code>{{ formatBytes(state.explorer.listing.total_bytes) }}</code> stored on disk</span>
                </div>
              </div>

              <!-- Dual Upload Box: Web Browser Drag-and-Drop OR SFTP Bulk Upload -->
              <div class="upload-box">
                <div class="upload-tabs">
                  <div class="row">
                    <button class="btn" :class="{primary: state.explorer.uploadMethod==='web'}" @click="state.explorer.uploadMethod='web'">
                      Upload via Web Browser
                    </button>
                    <button class="btn" :class="{primary: state.explorer.uploadMethod==='sftp'}" @click="state.explorer.uploadMethod='sftp'">
                      Upload via SFTP (Bulk / Large Libraries)
                    </button>
                  </div>
                  <span class="muted">Destination: <code>/{{ state.explorer.currentDir }}</code></span>
                </div>

                <div v-if="state.explorer.uploadMethod==='web'"
                     class="dropzone"
                     :class="{dragging: state.explorer.isDragging}"
                     @dragover.prevent="state.explorer.isDragging = true"
                     @dragleave="state.explorer.isDragging = false"
                     @drop="handleDropFiles">
                  <div style="font-weight:700;font-size:0.98rem;margin-bottom:0.3rem">
                    Drag &amp; drop audio files here to upload into <code>/{{ state.explorer.currentDir }}</code>
                  </div>
                  <div class="muted" style="margin-bottom:0.85rem">
                    Supports FLAC, WAV, AIFF, MP3, Ogg Vorbis, Opus, and M4A/AAC. Tags and ITU-R BS.1770-4 loudness are indexed automatically.
                  </div>
                  <div class="row" style="justify-content:center">
                    <label class="btn primary" style="margin:0">
                      Select Files...
                      <input type="file" multiple accept="audio/*,.flac,.wav,.aiff,.aif,.mp3,.ogg,.opus,.m4a,.aac" style="display:none" @change="uploadBrowserFiles">
                    </label>
                    <label class="btn" style="margin:0">
                      Select Album Folder...
                      <input type="file" multiple webkitdirectory directory style="display:none" @change="uploadBrowserFiles">
                    </label>
                  </div>

                  <div v-if="state.explorer.uploading" style="max-width:420px;margin:0.9rem auto 0;text-align:left">
                    <div class="between muted" style="font-size:0.8rem;margin-bottom:0.25rem">
                      <span>{{ state.explorer.uploadLabel }}</span>
                      <span>{{ state.explorer.uploadPct }}%</span>
                    </div>
                    <div class="progress-track">
                      <div class="progress-bar" :style="{width: state.explorer.uploadPct + '%'}"></div>
                    </div>
                  </div>

                  <div class="muted" style="margin-top:0.85rem;font-size:0.82rem">
                    Uploading gigabytes of lossless multi-disc albums?
                    <a href="#" @click.prevent="state.explorer.uploadMethod='sftp'">Switch to SFTP Bulk Upload (Port {{ state.sftpInfo.port || 2022 }})</a>
                  </div>
                </div>

                <div v-else style="padding:1rem;background:var(--bg)">
                  <div class="between" style="margin-bottom:0.75rem">
                    <div>
                      <strong>Bulk Upload via SFTP (FileZilla, WinSCP, Cyberduck, or CLI)</strong>
                      <div class="muted">Drop entire folder trees over SFTP using your Studio email &amp; password. Completed transfers index into Music Files automatically.</div>
                    </div>
                    <button class="btn primary" @click="state.activeTab='sftp_upload'">Manage SFTP Access &rarr;</button>
                  </div>
                  <div class="grid-3">
                    <div style="padding:0.65rem;border:1px solid var(--border);border-radius:6px;background:var(--panel)">
                      <div class="muted" style="font-size:0.76rem">Host &amp; Port</div>
                      <code>{{ locationHostname() }} : {{ state.sftpInfo.port || 2022 }}</code>
                    </div>
                    <div style="padding:0.65rem;border:1px solid var(--border);border-radius:6px;background:var(--panel)">
                      <div class="muted" style="font-size:0.76rem">Remote Station Path</div>
                      <code>/{{ currentStation.slug }}/{{ state.explorer.currentDir ? state.explorer.currentDir + '/' : '' }}</code>
                    </div>
                    <div style="padding:0.65rem;border:1px solid var(--border);border-radius:6px;background:var(--panel)">
                      <div class="muted" style="font-size:0.76rem">CLI Quickconnect</div>
                      <code>sftp -P {{ state.sftpInfo.port || 2022 }} {{ locationHostname() }}:/{{ currentStation.slug }}/</code>
                    </div>
                  </div>
                </div>
              </div>
            </div>

            <!-- File Manager Table Card -->
            <div class="card">
              <!-- Breadcrumbs + Search + New Folder -->
              <div class="between" style="padding-bottom:0.8rem;border-bottom:1px solid var(--border);margin-bottom:0.8rem">
                <div class="row">
                  <span class="muted">Directory:</span>
                  <button class="btn" :class="{primary: !state.explorer.currentDir && !state.explorer.search}" @click="navigateDir('')">Home</button>
                  <template v-for="(seg, idx) in breadcrumbs" :key="idx">
                    <span class="muted">/</span>
                    <button class="btn" :class="{primary: idx === breadcrumbs.length - 1 && !state.explorer.search}" @click="navigateBreadcrumbIndex(idx)">
                      {{ seg }}
                    </button>
                  </template>
                  <button class="btn" v-if="state.explorer.currentDir" @click="navigateUp">&uarr; Up</button>
                </div>

                <div class="row">
                  <input type="text" style="width:220px;margin:0" v-model="state.explorer.search" @input="onExplorerSearchInput" placeholder="Search all files &amp; folders...">
                  <button class="btn" v-if="state.explorer.search" @click="state.explorer.search='';refreshExplorerListing()">Clear</button>
                  <button class="btn" @click="state.explorer.showNewFolder = !state.explorer.showNewFolder">+ New Folder</button>
                </div>
              </div>

              <!-- New Folder Inline Bar -->
              <div v-if="state.explorer.showNewFolder" class="alert" style="margin-bottom:0.8rem">
                <div class="between">
                  <div class="row" style="flex:1">
                    <strong>New Folder in <code>/{{ state.explorer.currentDir }}</code>:</strong>
                    <input type="text" style="margin:0;max-width:280px" v-model="state.explorer.newFolderName" @keyup.enter="createExplorerFolder" placeholder="e.g. Verdi or Otello">
                  </div>
                  <div class="row">
                    <button class="btn primary" @click="createExplorerFolder">Create Folder</button>
                    <button class="btn" @click="state.explorer.showNewFolder=false">Cancel</button>
                  </div>
                </div>
              </div>

              <!-- Batch Action Toolbar -->
              <div class="between" style="padding:0.65rem 0.85rem;background:var(--bg);border:1px solid var(--border);border-radius:6px;margin-bottom:0.8rem">
                <div class="row">
                  <strong v-if="selectedKeys.length">{{ selectedKeys.length }} item(s) selected</strong>
                  <span class="muted" v-else>Select files or folders below for batch actions</span>
                  <a href="#" v-if="selectedKeys.length" @click.prevent="state.explorer.selected={};state.explorer.showPlaylistPopover=false">Clear</a>
                </div>
                <div class="row">
                  <button class="btn" :class="{primary: selectedKeys.length > 0}" :disabled="!selectedKeys.length" @click="toggleBatchPlaylistPopover">
                    Set Playlists &#9662;
                  </button>
                  <button class="btn" :disabled="!selectedKeys.length" @click="openMoveSelected">Move...</button>
                  <button class="btn" :disabled="!selectedKeys.length" @click="batchQueueSelected">Queue Next</button>
                  <button class="btn danger" :disabled="!selectedKeys.length" @click="batchDeleteSelected">Delete</button>
                </div>
              </div>

              <!-- Batch Set Playlists Drawer -->
              <div v-if="state.explorer.showPlaylistPopover && selectedKeys.length" class="alert" style="margin-bottom:0.8rem">
                <div class="between" style="margin-bottom:0.6rem">
                  <strong>Assign {{ selectedKeys.length }} Selected Item(s) to Playlists</strong>
                  <button class="btn" @click="state.explorer.showPlaylistPopover=false">Close</button>
                </div>
                <div class="grid-3" style="margin-bottom:0.75rem">
                  <label v-for="pl in currentStation.playlists" :key="pl.id" style="display:flex;align-items:center;gap:0.5rem;padding:0.5rem;border:1px solid var(--border);border-radius:6px;background:var(--bg);color:var(--text);margin:0;cursor:pointer">
                    <input type="checkbox" v-model="state.explorer.batchPlaylistsChecked[pl.id]">
                    <span><strong>{{ pl.name }}</strong></span>
                  </label>
                </div>
                <div class="between">
                  <input type="text" style="margin:0;max-width:300px" v-model="state.explorer.batchNewPlaylistName" placeholder="Or create &amp; assign to new playlist name...">
                  <button class="btn primary" @click="applyBatchPlaylistAssignment">Save Playlist Assignments</button>
                </div>
              </div>

              <!-- Batch Move Prompt -->
              <div v-if="state.explorer.showMovePrompt" class="alert" style="margin-bottom:0.8rem">
                <div class="between">
                  <div class="row">
                    <strong>Move {{ selectedKeys.length }} item(s) to:</strong>
                    <select style="width:auto;margin:0" v-model="state.explorer.moveTargetDir">
                      <option value="">/ (Home Root)</option>
                      <option v-for="fd in state.explorer.listing.all_folders" :key="fd" :value="fd">/{{ fd }}</option>
                    </select>
                  </div>
                  <div class="row">
                    <button class="btn primary" @click="confirmMoveSelected">Move Here</button>
                    <button class="btn" @click="state.explorer.showMovePrompt=false">Cancel</button>
                  </div>
                </div>
              </div>

              <!-- Rename Prompt -->
              <div v-if="state.explorer.showRenamePrompt" class="alert" style="margin-bottom:0.8rem">
                <div class="between">
                  <div class="row" style="flex:1">
                    <strong>Rename to:</strong>
                    <input type="text" style="margin:0;max-width:300px" v-model="state.explorer.renameNewName" @keyup.enter="confirmRenamePrompt">
                  </div>
                  <div class="row">
                    <button class="btn primary" @click="confirmRenamePrompt">Rename</button>
                    <button class="btn" @click="state.explorer.showRenamePrompt=false">Cancel</button>
                  </div>
                </div>
              </div>

              <!-- Inline Audio Preview Player -->
              <div v-if="state.explorer.auditionPath" class="alert success" style="margin-bottom:0.8rem">
                <div class="between">
                  <span>&#9654; <strong>Auditioning:</strong> {{ state.explorer.auditionTitle }}</span>
                  <button class="btn" @click="state.explorer.auditionPath=''">Stop Preview</button>
                </div>
                <audio controls autoplay style="width:100%;margin-top:0.5rem" :src="state.explorer.auditionPath"></audio>
              </div>

              <!-- Unified Folders + Audio Tracks Explorer Table -->
              <table>
                <thead>
                  <tr>
                    <th style="width:32px"><input type="checkbox" :checked="allVisibleSelected" @change="toggleSelectAllVisible"></th>
                    <th>Name / Title</th>
                    <th>Artist &amp; Album</th>
                    <th>Size / Loudness</th>
                    <th>Playlists</th>
                    <th style="text-align:right">Actions</th>
                  </tr>
                </thead>
                <tbody>
                  <!-- Folder Rows -->
                  <tr v-for="fd in state.explorer.listing.folders" :key="'dir:' + fd.relative_path">
                    <td><input type="checkbox" v-model="state.explorer.selected['dir:' + fd.relative_path]"></td>
                    <td>
                      <a href="#" @click.prevent="navigateDir(fd.relative_path)" style="font-weight:700">
                        <span class="badge" style="margin-right:0.4rem">DIR</span>{{ fd.name }}/
                      </a>
                    </td>
                    <td class="muted">
                      Folder &bull; <span v-if="fd.subfolder_count">{{ fd.subfolder_count }} subfolder(s), </span>{{ fd.track_count }} track(s)
                    </td>
                    <td class="muted">&mdash;</td>
                    <td>
                      <span class="badge ok" v-for="pl in playlistsForFolder(fd.relative_path)" :key="pl.id" style="margin-right:0.25rem">{{ pl.name }}</span>
                      <span class="muted" v-if="!playlistsForFolder(fd.relative_path).length">Folder</span>
                    </td>
                    <td style="text-align:right">
                      <div class="row" style="justify-content:flex-end">
                        <button class="btn" style="padding:0.2rem 0.55rem;font-size:0.78rem" @click="navigateDir(fd.relative_path)">Open</button>
                        <button class="btn" style="padding:0.2rem 0.55rem;font-size:0.78rem" @click="openRenamePrompt('dir:' + fd.relative_path, fd.name)">Rename</button>
                        <button class="btn danger" style="padding:0.2rem 0.55rem;font-size:0.78rem" @click="deleteLibraryPath(fd.relative_path)">Delete</button>
                      </div>
                    </td>
                  </tr>

                  <!-- Audio File Rows -->
                  <tr v-for="t in state.explorer.listing.files" :key="'file:' + t.relative_path">
                    <td><input type="checkbox" v-model="state.explorer.selected['file:' + t.relative_path]"></td>
                    <td>
                      <div class="row" style="align-items:flex-start;flex-wrap:nowrap">
                        <button class="btn" style="padding:0.15rem 0.45rem;font-size:0.76rem" @click="auditionTrack(t)">&#9654;</button>
                        <div>
                          <div>
                            <strong>{{ t.title }}</strong>
                            <span class="badge ok" v-if="t.cue_in_frames_48k || t.cue_out_frames_48k" style="margin-left:0.35rem">cued</span>
                            <span class="badge danger" v-if="t.is_encrypted" style="margin-left:0.35rem">encrypted</span>
                            <span class="badge warn" v-if="t.is_clipped" style="margin-left:0.35rem">clipped ({{ t.clipped_play_count }}/2)</span>
                          </div>
                          <div class="muted" style="font-size:0.78rem"><code>{{ state.explorer.search ? t.relative_path : t.file_name }}</code></div>
                        </div>
                      </div>
                    </td>
                    <td>
                      <div>{{ t.artist || '—' }}</div>
                      <div class="muted" style="font-size:0.78rem">{{ t.album || '—' }} &bull; <code>Disc {{ t.disc_number }}.{{ String(t.track_number).padStart(2, '0') }}</code></div>
                    </td>
                    <td>
                      <div><code>{{ formatBytes(t.size_bytes) }}</code></div>
                      <div class="muted" style="font-size:0.78rem" v-if="t.track_lufs != null"><code>{{ t.track_lufs.toFixed(1) }} LUFS</code></div>
                    </td>
                    <td>
                      <template v-if="playlistsForTrack(t.relative_path).length">
                        <span class="badge ok" v-for="pl in playlistsForTrack(t.relative_path)" :key="pl.id" style="margin-right:0.25rem">{{ pl.name }}</span>
                      </template>
                      <span class="badge warn" v-else>Unassigned</span>
                    </td>
                    <td style="text-align:right">
                      <div class="row" style="justify-content:flex-end">
                        <button class="btn" style="padding:0.2rem 0.55rem;font-size:0.78rem" @click="openTagEditor(t)">Edit</button>
                        <button class="btn" style="padding:0.2rem 0.55rem;font-size:0.78rem" @click="openCueEditor(t)">Cues</button>
                        <button class="btn" style="padding:0.2rem 0.55rem;font-size:0.78rem" @click="openRenamePrompt('file:' + t.relative_path, t.file_name)">Rename</button>
                        <button class="btn danger" style="padding:0.2rem 0.55rem;font-size:0.78rem" @click="deleteLibraryPath(t.relative_path)">Delete</button>
                      </div>
                    </td>
                  </tr>

                  <tr v-if="!state.explorer.listing.folders.length && !state.explorer.listing.files.length">
                    <td colspan="6" class="muted" style="text-align:center;padding:2rem 1rem">
                      This folder is empty. Drag &amp; drop audio files into the upload area above, click <strong>Select Files...</strong>, or upload via <strong>SFTP</strong>.
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>

            <!-- Quarantined Media Notice (if any) -->
            <div class="card" v-if="state.quarantined.length">
              <h3>Quarantined / Unplayable Media ({{ state.quarantined.length }})</h3>
              <table>
                <thead><tr><th>Path</th><th>Status</th><th>True Peak</th><th>Clipped Airings</th></tr></thead>
                <tbody>
                  <tr v-for="m in state.quarantined" :key="m.relative_path">
                    <td><code>{{ m.relative_path }}</code></td>
                    <td>
                      <span class="badge danger" v-if="m.is_encrypted">DRM encrypted — skipped</span>
                      <span class="badge warn" v-else-if="m.clipped_play_count >= 2">quarantined (2/2 plays)</span>
                      <span class="badge warn" v-else>clipped warning</span>
                    </td>
                    <td>{{ m.true_peak_dbfs?.toFixed(1) }} dBTP</td>
                    <td>{{ m.clipped_play_count }} / 2</td>
                  </tr>
                </tbody>
              </table>
            </div>

            <!-- On-Demand Metadata Modal (Never blocks the file table unless opened) -->
            <div class="modal-backdrop" v-if="state.tagEditor.open" @click.self="state.tagEditor.open=false">
              <div class="modal-card">
                <div class="between" style="margin-bottom:0.8rem">
                  <div>
                    <h3 style="margin:0">Edit Track Metadata</h3>
                    <div class="muted"><code>{{ state.tagEditor.relative_path }}</code></div>
                  </div>
                  <button class="btn" @click="state.tagEditor.open=false">Close</button>
                </div>
                <div class="grid-2">
                  <div><label>Title</label><input type="text" v-model="state.tagEditor.title"></div>
                  <div><label>Artist / Performer</label><input type="text" v-model="state.tagEditor.artist"></div>
                  <div><label>Composer</label><input type="text" v-model="state.tagEditor.composer"></div>
                  <div><label>Album / Work</label><input type="text" v-model="state.tagEditor.album"></div>
                  <div><label>Disc Number</label><input type="number" v-model="state.tagEditor.disc_number"></div>
                  <div><label>Track Number</label><input type="number" v-model="state.tagEditor.track_number"></div>
                </div>
                <div class="row" style="justify-content:flex-end">
                  <button class="btn" @click="state.tagEditor.open=false">Cancel</button>
                  <button class="btn primary" @click="saveTrackMetadata">Save Metadata</button>
                </div>
              </div>
            </div>

            <!-- On-Demand Waveform & Sample-Accurate 48 kHz Cue Modal -->
            <div class="modal-backdrop" v-if="state.cueEditor.open" @click.self="state.cueEditor.open=false">
              <div class="modal-card">
                <div class="between" style="margin-bottom:0.8rem">
                  <div>
                    <h3 style="margin:0">Waveform &amp; Sample-Accurate Cue Points</h3>
                    <div class="muted">{{ state.cueEditor.title }} &bull; <code>{{ state.cueEditor.relative_path }}</code></div>
                  </div>
                  <button class="btn" @click="state.cueEditor.open=false">Close</button>
                </div>
                <div v-if="state.cueEditor.waveform" style="margin-bottom:0.8rem">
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
                    <button class="btn" @click="applySuggestedSilenceTrim">Auto-Trim Silence (-54 dBFS)</button>
                  </div>
                </div>
                <div class="grid-3">
                  <div><label>Cue In (seconds)</label><input type="number" step="0.01" v-model="state.cueEditor.cue_in_sec"></div>
                  <div><label>Cue Out (seconds)</label><input type="number" step="0.01" v-model="state.cueEditor.cue_out_sec"></div>
                  <div><label>Track Crossfade (ms; bypassed inside Albums)</label><input type="number" v-model="state.cueEditor.crossfade_ms"></div>
                </div>
                <div class="row" style="justify-content:flex-end">
                  <button class="btn" @click="state.cueEditor.open=false">Cancel</button>
                  <button class="btn primary" @click="saveTrackCues">Save Cue Points</button>
                </div>
              </div>
            </div>
          </section>

          <!-- 3. DEDICATED MEDIA > PLAYLISTS PANEL -->
          <section v-if="state.activeTab==='playlists' && currentStation">
            <div class="card">
              <div class="between">
                <div>
                  <div class="muted" style="font-size:0.76rem;text-transform:uppercase;letter-spacing:0.06em;font-weight:700">Media &rsaquo; Playlists</div>
                  <h2 style="margin-bottom:0.2rem">Playlists &mdash; {{ currentStation.name }}</h2>
                  <p class="muted" style="margin:0">Random modes enforce deck cycling &amp; anti-repeat cooldowns. Started albums always play to completion before switching schedules.</p>
                </div>
                <div class="row">
                  <button class="btn" @click="state.activeTab='music_files'">&larr; Assign from Music Files</button>
                  <button class="btn primary" @click="resetPlaylistForm">+ New Playlist</button>
                </div>
              </div>
              <table style="margin-top:0.8rem">
                <thead>
                  <tr><th>Status</th><th>Playlist</th><th>Mode</th><th>Assigned Media</th><th>Priority / Weight</th><th>Actions</th></tr>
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
                      <span v-if="p.track_paths?.length && !p.scopes?.length">Selection List ({{ p.track_paths.length }} track(s))</span>
                      <span v-else-if="p.scopes?.length">Dynamic Folders ({{ p.scopes.length }})</span>
                      <span v-else>Dynamic Folders: Whole Library</span>
                    </td>
                    <td>Tier {{ p.priority }} (w={{ p.weight }})</td>
                    <td>
                      <div class="row">
                        <button class="btn" @click="editPlaylist(p)">Edit</button>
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
                <h3>{{ state.playlistForm.id ? 'Edit Playlist: ' + state.playlistForm.name : 'Create New Playlist' }}</h3>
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
                    <option value="track_sequential">Sequential Tracks (Curated Order)</option>
                  </select>
                </div>
                <div><label>Inter-Album Breathing Pause (ms)</label><input type="number" v-model="state.playlistForm.inter_album_pause_ms"></div>
              </div>
              <div class="grid-3">
                <div><label>Priority Tier (1..100, highest active wins)</label><input type="number" v-model="state.playlistForm.priority"></div>
                <div><label>Equal-Tier Weight (1..100)</label><input type="number" v-model="state.playlistForm.weight"></div>
                <div><label>Artist Cooldown Minutes (0 = Single-Artist Special)</label><input type="number" v-model="state.playlistForm.avoid_same_artist_minutes"></div>
              </div>

              <!-- EITHER / OR MEDIA SELECTION: Dynamic Folders OR Full-Library Checkbox List -->
              <div style="border-top:1px solid var(--border);padding-top:0.9rem;margin-top:0.4rem">
                <h4 style="margin-bottom:0.25rem">Playlist Media Source (Choose One)</h4>
                <p class="muted" style="margin-top:0">
                  Either link <strong>Dynamic Folders</strong> (auto-includes future uploads) OR pick directly from the <strong>Library Selection List</strong> (check whole albums in one click or individual tracks).
                </p>
                <div class="grid-2" style="margin-bottom:0.9rem">
                  <button class="btn" :class="{primary: state.playlistForm.source_mode==='dynamic_folders'}" @click="state.playlistForm.source_mode='dynamic_folders'" style="justify-content:space-between;padding:0.75rem 0.9rem">
                    <span><strong>Option A: Dynamic Folders</strong> (Auto-syncs future uploads)</span>
                    <span class="badge">{{ state.playlistForm.source_mode==='dynamic_folders' ? 'Selected' : 'Switch' }}</span>
                  </button>
                  <button class="btn" :class="{primary: state.playlistForm.source_mode==='library_list'}" @click="state.playlistForm.source_mode='library_list'" style="justify-content:space-between;padding:0.75rem 0.9rem">
                    <span><strong>Option B: Library Selection List</strong> (Albums &amp; Tracks Checkboxes)</span>
                    <span class="badge">{{ state.playlistForm.source_mode==='library_list' ? 'Selected' : 'Switch' }}</span>
                  </button>
                </div>

                <!-- Option A: Dynamic Folders Checkbox List -->
                <div v-if="state.playlistForm.source_mode==='dynamic_folders'" style="padding:0.9rem;border:1px solid var(--border);border-radius:6px;background:var(--bg);margin-bottom:0.9rem">
                  <div class="between" style="padding-bottom:0.6rem;border-bottom:1px solid var(--border);margin-bottom:0.6rem">
                    <label style="display:flex;align-items:center;gap:0.5rem;margin:0;color:var(--text);font-weight:700;cursor:pointer">
                      <input type="checkbox" :checked="state.playlistForm.scopes.length === 0" @change="$event.target.checked && (state.playlistForm.scopes = [])">
                      <span>Whole Station Library (All Current &amp; Future Folders)</span>
                    </label>
                    <span class="muted">{{ state.playlistForm.scopes.length ? state.playlistForm.scopes.length + ' folder(s) checked' : 'Playing from entire library' }}</span>
                  </div>
                  <div style="max-height:260px;overflow-y:auto">
                    <label v-for="fd in allDynamicFolders" :key="fd"
                           :style="{paddingLeft: fd.includes('/') ? '1.5rem' : '0.3rem'}"
                           style="display:flex;align-items:center;gap:0.5rem;padding-top:0.35rem;padding-bottom:0.35rem;margin:0;color:var(--text);cursor:pointer">
                      <input type="checkbox"
                             :checked="isDynamicFolderChecked(fd) || isDynamicFolderCoveredByParent(fd)"
                             :disabled="isDynamicFolderCoveredByParent(fd)"
                             @change="toggleDynamicFolderScope(fd, $event)">
                      <span class="badge">DIR</span>
                      <code>{{ fd }}/</code>
                      <span class="muted" v-if="isDynamicFolderCoveredByParent(fd)">(included via parent folder)</span>
                    </label>
                    <p class="muted" v-if="!allDynamicFolders.length" style="margin:0.4rem 0">No folders in library yet — upload folders in Music Files.</p>
                  </div>
                </div>

                <!-- Option B: Full-Library Scrollable Album + Track Checkbox List -->
                <div v-else style="padding:0.9rem;border:1px solid var(--border);border-radius:6px;background:var(--bg);margin-bottom:0.9rem">
                  <div class="between" style="margin-bottom:0.75rem">
                    <div class="row">
                      <strong>{{ state.playlistForm.track_paths.length }} of {{ totalCatalogTracksCount }} track(s) checked</strong>
                      <button class="btn" @click="checkAllLibraryTracks(true)">Check All</button>
                      <button class="btn" @click="checkAllLibraryTracks(false)">Clear All</button>
                    </div>
                    <div class="row">
                      <input type="text" style="width:220px;margin:0" v-model="state.playlistForm.listFilter" placeholder="Optional quick filter...">
                      <button class="btn" v-if="state.playlistForm.listFilter" @click="state.playlistForm.listFilter=''">Clear</button>
                    </div>
                  </div>

                  <div style="max-height:340px;overflow-y:auto">
                    <div v-for="alb in playlistCatalogAlbums" :key="alb.album_key" style="border:1px solid var(--border);border-radius:6px;background:var(--panel);margin-bottom:0.65rem;overflow:hidden">
                      <div class="between" style="padding:0.55rem 0.75rem;background:var(--panel-alt);border-bottom:1px solid var(--border)">
                        <label style="display:flex;align-items:center;gap:0.55rem;margin:0;color:var(--text);font-weight:700;cursor:pointer">
                          <input type="checkbox" :checked="isWholeAlbumChecked(alb)" @change="toggleWholeAlbumInPlaylist(alb, $event)">
                          <span>{{ alb.artist || alb.artist_folder || 'Library' }} &mdash; {{ alb.album_title || alb.album_folder }}</span>
                          <span class="badge" :class="isWholeAlbumChecked(alb) ? 'ok' : ''">{{ albumCheckedTrackCount(alb) }} / {{ alb.tracks.length }} tracks</span>
                        </label>
                        <button class="btn" style="padding:0.15rem 0.5rem;font-size:0.75rem" @click="state.playlistForm.collapsedAlbums[alb.album_key] = !state.playlistForm.collapsedAlbums[alb.album_key]">
                          {{ state.playlistForm.collapsedAlbums[alb.album_key] ? 'Show Tracks' : 'Hide Tracks' }}
                        </button>
                      </div>
                      <div v-if="!state.playlistForm.collapsedAlbums[alb.album_key]">
                        <label v-for="t in alb.tracks" :key="t.relative_path" style="display:flex;align-items:center;justify-content:space-between;padding:0.4rem 0.75rem;border-bottom:1px solid var(--border);margin:0;color:var(--text);cursor:pointer">
                          <span style="display:flex;align-items:center;gap:0.55rem">
                            <input type="checkbox" :checked="state.playlistForm.track_paths.includes(t.relative_path)" @change="toggleSingleTrackInPlaylist(t.relative_path, $event)">
                            <code>{{ t.disc_number }}.{{ String(t.track_number).padStart(2, '0') }}</code>
                            <span>{{ t.title }}</span>
                          </span>
                          <span class="muted" v-if="t.track_lufs != null"><code>{{ t.track_lufs.toFixed(1) }} LUFS</code></span>
                        </label>
                      </div>
                    </div>
                    <p class="muted" v-if="!playlistCatalogAlbums.length">No tracks in library yet — upload audio files in Music Files first.</p>
                  </div>

                  <div v-if="state.playlistForm.play_mode==='track_sequential' && state.playlistForm.track_paths.length > 1" style="margin-top:0.75rem;padding-top:0.75rem;border-top:1px solid var(--border)">
                    <strong>Sequential Playback Order ({{ state.playlistForm.track_paths.length }} tracks)</strong>
                    <table style="margin-top:0.4rem">
                      <tbody>
                        <tr v-for="(tp, idx) in state.playlistForm.track_paths" :key="tp">
                          <td style="width:36px">{{ idx + 1 }}.</td>
                          <td><code>{{ tp }}</code></td>
                          <td style="text-align:right">
                            <div class="row" style="justify-content:flex-end">
                              <button class="btn" @click="moveCuratedTrack(idx, -1)">&uarr;</button>
                              <button class="btn" @click="moveCuratedTrack(idx, 1)">&darr;</button>
                            </div>
                          </td>
                        </tr>
                      </tbody>
                    </table>
                  </div>
                </div>
              </div>

              <div style="border-top:1px solid var(--border);padding-top:0.9rem;margin-top:0.4rem">
                <h4>Schedule Windows (Leave Empty for 24/7 Rotation)</h4>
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
                  <button class="btn" @click="addScheduleDraft">+ Add Window</button>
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

          <!-- 4. DEDICATED MEDIA > SFTP UPLOAD PANEL -->
          <section v-if="state.activeTab==='sftp_upload'">
            <div class="card">
              <div class="between">
                <div>
                  <div class="muted" style="font-size:0.76rem;text-transform:uppercase;letter-spacing:0.06em;font-weight:700">Media &rsaquo; SFTP Upload</div>
                  <h2 style="margin-bottom:0.2rem">SFTP Connection Info &amp; Account Access</h2>
                  <p class="muted" style="margin:0">
                    Bulk-upload large libraries using FileZilla, WinSCP, Cyberduck, or OpenSSH <code>sftp</code>. Shostakovich uses your existing Studio login once SFTP is enabled below.
                  </p>
                </div>
                <button class="btn" @click="state.activeTab='music_files'">&larr; Back to Music Files</button>
              </div>

              <div class="grid-3" style="margin-top:0.9rem">
                <div style="padding:0.75rem;border:1px solid var(--border);border-radius:6px;background:var(--bg)">
                  <div class="muted" style="font-size:0.78rem">Server Host</div>
                  <code>{{ locationHostname() }}</code>
                </div>
                <div style="padding:0.75rem;border:1px solid var(--border);border-radius:6px;background:var(--bg)">
                  <div class="muted" style="font-size:0.78rem">SFTP Port</div>
                  <code>{{ state.sftpInfo.port || 2022 }}</code>
                </div>
                <div style="padding:0.75rem;border:1px solid var(--border);border-radius:6px;background:var(--bg)">
                  <div class="muted" style="font-size:0.78rem">Remote Station Directory</div>
                  <code>/{{ currentStation ? currentStation.slug : 'station' }}/</code>
                </div>
              </div>

              <pre class="cmd" style="margin-top:0.9rem">sftp -P {{ state.sftpInfo.port || 2022 }} your-email@{{ locationHostname() }}:/{{ currentStation ? currentStation.slug : 'station' }}/</pre>
            </div>

            <div class="card">
              <h3>Authorized SFTP Users</h3>
              <table>
                <thead><tr><th>User</th><th>Role</th><th>SFTP Access</th><th>Optional SSH Public Key</th></tr></thead>
                <tbody>
                  <tr v-for="u in state.users" :key="u.id">
                    <td><strong>{{ u.display_name }}</strong><br><span class="muted">{{ u.email }}</span></td>
                    <td><span class="badge">{{ u.is_platform_admin ? 'Platform Admin' : 'Station User' }}</span></td>
                    <td>
                      <span class="badge" :class="u.can_use_sftp ? 'ok' : ''">{{ u.can_use_sftp ? 'ENABLED' : 'OFF' }}</span>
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
          </section>

          <!-- 5. STREAMS & AUDIO DSP -->
          <section v-if="state.activeTab==='streams_dsp' && currentStation">
            <div class="card">
              <h2>Stream Mounts &amp; MP3 Psychoacoustic Profile</h2>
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
                  <h3>HTTP Live Streaming (HLS)</h3>
                  <p class="muted" style="margin:0">
                    Independent adaptive segmented stream served statically via <code>nginx</code> at <code>/{{ currentStation.slug }}/hls/live.m3u8</code>.
                  </p>
                </div>
                <button class="btn" :class="currentStation.enable_hls ? 'danger' : 'primary'" @click="saveHLSSettings(currentStation, !currentStation.enable_hls)">
                  {{ currentStation.enable_hls ? 'Turn Off HLS Stream' : 'Turn On HLS Stream' }}
                </button>
              </div>
              <div v-if="currentStation.enable_hls" style="margin-top:0.9rem;padding:0.85rem;border:1px solid var(--border);border-radius:6px;background:var(--bg)">
                <div class="grid-2">
                  <div>
                    <label>Segment Length (seconds)</label>
                    <select v-model="currentStation.hls_segment_length_sec" @change="saveHLSSettings(currentStation, true)" style="margin:0">
                      <option :value="2">2 seconds</option>
                      <option :value="4">4 seconds (Recommended)</option>
                      <option :value="6">6 seconds</option>
                    </select>
                  </div>
                  <div>
                    <label>Adaptive Bitrate Variants</label>
                    <div class="row">
                      <label v-for="kbps in [256, 192, 128, 64]" :key="kbps" style="display:inline-flex;align-items:center;gap:0.35rem;padding:0.35rem 0.65rem;border:1px solid var(--border);border-radius:6px;background:var(--panel);color:var(--text);margin:0;cursor:pointer">
                        <input type="checkbox" :checked="hasHLSBitrate(currentStation, kbps)" @change="saveHLSSettings(currentStation, true, kbps)">
                        <span>{{ kbps }} kbps</span>
                      </label>
                    </div>
                  </div>
                </div>
              </div>
            </div>

            <div class="card">
              <h3>Broadcast Audio Processor (48 kHz)</h3>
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
                <label><input type="checkbox" v-model="currentStation.share_encoders"> Share encoders between streams with identical format, profile &amp; bitrate</label>
                <label><input type="checkbox" v-model="currentStation.record_live_dj"> Record Live DJ broadcasts to MP3</label>
              </div>
              <button class="btn primary" @click="saveDSP(currentStation)">Apply Broadcast DSP Settings</button>
            </div>
          </section>

          <!-- 6. LIVE DJ, WEBDJ & AUTOMATION HOOKS -->
          <section v-if="state.activeTab==='webdj' && currentStation">
            <div class="card">
              <div class="between">
                <div>
                  <h2>In-Browser Studio WebDJ (48 kHz Stereo WebSocket Direct to Station DSP)</h2>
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
              <label>Automation Script (16 MiB cap, 250k instruction budget, os/io/package disabled)</label>
              <textarea v-model="state.luaForm.script_source" placeholder="shostakovich.on_metadata(function(t) return t end)"></textarea>
              <button class="btn primary" @click="saveLua">Validate in Staging VM &amp; Save</button>
            </div>
          </section>

          <!-- 7. PODCASTS & RECORDED BROADCASTS RSS 2.0 -->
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

          <!-- 8. STORAGE LOCATIONS & HOST COMMANDS -->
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
              <h3>Guided Off-Jail / Off-Chroot Host Preparation (FreeBSD ZFS/UFS &amp; Init-Neutral Linux)</h3>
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

          <!-- 9. USERS & OPT-IN METADATA SERVICES -->
          <section v-if="state.activeTab==='users_meta'">
            <div class="card">
              <h2>Add User Account</h2>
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

            <div class="card">
              <h3>Online Metadata &amp; Artwork Services (All Disabled by Default)</h3>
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
