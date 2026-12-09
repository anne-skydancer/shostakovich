// SPDX-License-Identifier: GPL-3.0-only

#![forbid(unsafe_code)]

//! Sandboxed Lua 5.4 scripting engine (`mlua`) replacing Liquidsoap.
//!
//! Enforces the core rule: *"Lua describes and decides; Rust processes audio."*
//! Dangerous standard libraries (`os`, `io`, `debug`, `package`, `dofile`, `loadfile`,
//! `require`) are omitted at VM birth; every script runs under a hard heap memory limit,
//! VM instruction quota, and wall-clock deadline on a dedicated non-real-time worker thread.

use mlua::{Function, HookTriggers, Lua, LuaOptions, StdLib, Table, Value, VmState};
use serde::{Deserialize, Serialize};
use std::sync::atomic::{AtomicU32, Ordering};
use std::sync::mpsc::{self, SyncSender};
use std::sync::{Arc, Mutex};
use std::thread;
use std::time::{Duration, Instant};

/// Six custom script insertion slots matching AzuraCast's configuration layout.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum LuaHookSlot {
    Top,
    PrePlaylists,
    PreLive,
    PreCrossfade,
    Main,
    Bottom,
}

impl LuaHookSlot {
    /// Deterministic evaluation order when assembling a station's Lua script bundle.
    pub const ORDERED: [Self; 6] = [
        Self::Top,
        Self::PrePlaylists,
        Self::PreLive,
        Self::PreCrossfade,
        Self::Main,
        Self::Bottom,
    ];

    /// Canonical wire/database identifier.
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Top => "top",
            Self::PrePlaylists => "pre_playlists",
            Self::PreLive => "pre_live",
            Self::PreCrossfade => "pre_crossfade",
            Self::Main => "main",
            Self::Bottom => "bottom",
        }
    }
}

/// Configured source script for one [`LuaHookSlot`].
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct LuaHookScript {
    pub slot: LuaHookSlot,
    #[serde(default)]
    pub is_enabled: bool,
    #[serde(default)]
    pub script_source: String,
}

/// Resource bounds applied to each station's sandboxed Lua 5.4 VM (`mlua`).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub struct LuaSandboxLimits {
    /// Maximum heap memory allocated by the Lua VM in bytes.
    pub max_memory_bytes: usize,
    /// Maximum VM instructions permitted per event callback before aborting to fallback.
    pub max_instructions_per_call: u32,
    /// Wall-clock deadline in milliseconds for non-blocking hook completion.
    pub deadline_ms: u64,
}

impl Default for LuaSandboxLimits {
    fn default() -> Self {
        Self {
            max_memory_bytes: 16 * 1024 * 1024, // 16 MiB
            max_instructions_per_call: 250_000,
            deadline_ms: 50,
        }
    }
}

/// Track metadata passed into `shostakovich.on_metadata` / `shostakovich.on_track_start`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct LuaTrackContext {
    pub title: String,
    pub artist: String,
    pub album: String,
    pub playlist: String,
}

/// Sandboxed per-station Lua 5.4 VM instance.
pub struct LuaStationRuntime {
    lua: Lua,
    limits: LuaSandboxLimits,
    instruction_counter: Arc<AtomicU32>,
    call_deadline: Arc<Mutex<Instant>>,
    logs: Arc<Mutex<Vec<String>>>,
}

impl LuaStationRuntime {
    /// Creates a hardened Lua 5.4 VM with only pure data/math libraries (`table`, `string`,
    /// `math`, `utf8`), zero filesystem/process/package globals, enforced heap limit, and
    /// instruction-budget + wall-clock deadline hooks, then loads all enabled slots in
    /// [`LuaHookSlot::ORDERED`] sequence.
    pub fn new(hooks: &[LuaHookScript], limits: LuaSandboxLimits) -> Result<Self, String> {
        let safe_libs = StdLib::TABLE | StdLib::STRING | StdLib::MATH | StdLib::UTF8;
        let lua = Lua::new_with(safe_libs, LuaOptions::new())
            .map_err(|e| format!("lua init failed: {e}"))?;

        lua.set_memory_limit(limits.max_memory_bytes)
            .map_err(|e| format!("lua set_memory_limit failed: {e}"))?;

        // Strip raw file-loading base globals (`dofile`, `loadfile`) while keeping pure expression execution.
        {
            let globals = lua.globals();
            for forbidden in [
                "dofile",
                "loadfile",
                "collectgarbage",
                "os",
                "io",
                "debug",
                "package",
                "require",
            ] {
                let _ = globals.set(forbidden, Value::Nil);
            }
        }

        let instruction_counter = Arc::new(AtomicU32::new(0));
        let call_deadline = Arc::new(Mutex::new(
            Instant::now() + Duration::from_millis(limits.deadline_ms.max(1)),
        ));
        let logs: Arc<Mutex<Vec<String>>> = Arc::new(Mutex::new(Vec::new()));

        // Install instruction-quota & wall-clock deadline watchdog hook (checked every 256 VM instructions).
        {
            let counter = Arc::clone(&instruction_counter);
            let deadline = Arc::clone(&call_deadline);
            let max_inst = limits.max_instructions_per_call.max(256);
            lua.set_hook(
                HookTriggers::new().every_nth_instruction(256),
                move |_lua, _debug| {
                    let used = counter.fetch_add(256, Ordering::Relaxed) + 256;
                    if used > max_inst {
                        return Err(mlua::Error::RuntimeError(
                            "lua sandbox: instruction quota exceeded".into(),
                        ));
                    }
                    if Instant::now() > *deadline.lock().expect("deadline lock") {
                        return Err(mlua::Error::RuntimeError(
                            "lua sandbox: wall-clock deadline exceeded".into(),
                        ));
                    }
                    Ok(VmState::Continue)
                },
            );
        }

        // Install `shostakovich` host API table for event registration and bounded logging.
        {
            let shost = lua
                .create_table()
                .map_err(|e| format!("create shostakovich table: {e}"))?;
            let callbacks = lua
                .create_table()
                .map_err(|e| format!("create callbacks table: {e}"))?;
            shost
                .set("_callbacks", callbacks)
                .map_err(|e| format!("set _callbacks: {e}"))?;

            let log_sink = Arc::clone(&logs);
            let log_fn = lua
                .create_function(move |_, msg: String| {
                    let mut guard = log_sink.lock().expect("log lock");
                    if guard.len() < 128 {
                        guard.push(msg);
                    }
                    Ok(())
                })
                .map_err(|e| format!("create log fn: {e}"))?;
            shost
                .set("log", log_fn)
                .map_err(|e| format!("set log fn: {e}"))?;

            for cb_name in [
                "on_track_start",
                "on_metadata",
                "on_dj_connect",
                "on_dj_disconnect",
                "on_crossfade",
                "on_schedule_change",
            ] {
                let key = cb_name.to_string();
                let reg_fn = lua
                    .create_function(move |lua_ctx, func: Function| {
                        let root: Table = lua_ctx.globals().get("shostakovich")?;
                        let cbs: Table = root.get("_callbacks")?;
                        cbs.set(key.as_str(), func)?;
                        Ok(())
                    })
                    .map_err(|e| format!("create registrar {cb_name}: {e}"))?;
                shost
                    .set(cb_name, reg_fn)
                    .map_err(|e| format!("bind {cb_name}: {e}"))?;
            }

            lua.globals()
                .set("shostakovich", shost)
                .map_err(|e| format!("expose shostakovich global: {e}"))?;
        }

        let rt = Self {
            lua,
            limits,
            instruction_counter,
            call_deadline,
            logs,
        };

        // Execute enabled hook slots in strict canonical order (Top -> PrePlaylists -> PreLive -> PreCrossfade -> Main -> Bottom).
        for slot in LuaHookSlot::ORDERED {
            for h in hooks.iter().filter(|h| h.is_enabled && h.slot == slot) {
                if h.script_source.trim().is_empty() {
                    continue;
                }
                rt.reset_budget();
                rt.lua
                    .load(&h.script_source)
                    .set_name(format!("hook:{}", slot.as_str()))
                    .exec()
                    .map_err(|e| format!("lua hook [{}] failed: {e}", slot.as_str()))?;
            }
        }

        Ok(rt)
    }

    /// Validates a bundle of hook scripts inside an isolated staging VM without touching any live station.
    pub fn validate_staging(
        hooks: &[LuaHookScript],
        limits: LuaSandboxLimits,
    ) -> Result<(), String> {
        let _staging = Self::new(hooks, limits)?;
        Ok(())
    }

    fn reset_budget(&self) {
        self.instruction_counter.store(0, Ordering::Relaxed);
        *self.call_deadline.lock().expect("deadline lock") =
            Instant::now() + Duration::from_millis(self.limits.deadline_ms.max(1));
    }

    /// Invokes `shostakovich.on_metadata(track)` if registered, returning rewritten metadata
    /// or falling back deterministically to `track` on any runtime/budget error.
    pub fn apply_on_metadata(&self, track: &LuaTrackContext) -> LuaTrackContext {
        self.reset_budget();
        let Ok(shost) = self.lua.globals().get::<Table>("shostakovich") else {
            return track.clone();
        };
        let Ok(cbs) = shost.get::<Table>("_callbacks") else {
            return track.clone();
        };
        let Ok(func) = cbs.get::<Function>("on_metadata") else {
            return track.clone();
        };

        let Ok(arg) = self.lua.create_table() else {
            return track.clone();
        };
        let _ = arg.set("title", track.title.as_str());
        let _ = arg.set("artist", track.artist.as_str());
        let _ = arg.set("album", track.album.as_str());
        let _ = arg.set("playlist", track.playlist.as_str());

        match func.call::<Value>(arg) {
            Ok(Value::Table(out_tbl)) => LuaTrackContext {
                title: out_tbl
                    .get::<String>("title")
                    .unwrap_or_else(|_| track.title.clone()),
                artist: out_tbl
                    .get::<String>("artist")
                    .unwrap_or_else(|_| track.artist.clone()),
                album: out_tbl
                    .get::<String>("album")
                    .unwrap_or_else(|_| track.album.clone()),
                playlist: track.playlist.clone(),
            },
            _ => track.clone(),
        }
    }

    /// Invokes `shostakovich.on_dj_connect(dj_name)` if registered; returns `true` (allow) by default
    /// or on script timeout/error so a faulty Lua hook cannot brick DJ failover unexpectedly unless it
    /// cleanly returns `false`.
    pub fn allow_dj_connect(&self, dj_username: &str) -> bool {
        self.reset_budget();
        let Ok(shost) = self.lua.globals().get::<Table>("shostakovich") else {
            return true;
        };
        let Ok(cbs) = shost.get::<Table>("_callbacks") else {
            return true;
        };
        let Ok(func) = cbs.get::<Function>("on_dj_connect") else {
            return true;
        };
        match func.call::<Value>(dj_username) {
            Ok(Value::Boolean(allowed)) => allowed,
            _ => true,
        }
    }

    /// Fires a non-returning notification callback (`on_track_start`, `on_dj_disconnect`, `on_schedule_change`).
    pub fn fire_event(&self, callback_name: &str, label: &str) {
        self.reset_budget();
        let Ok(shost) = self.lua.globals().get::<Table>("shostakovich") else {
            return;
        };
        let Ok(cbs) = shost.get::<Table>("_callbacks") else {
            return;
        };
        if let Ok(func) = cbs.get::<Function>(callback_name) {
            let _ = func.call::<Value>(label);
        }
    }

    pub fn logs(&self) -> Vec<String> {
        self.logs.lock().expect("log lock").clone()
    }
}

/// Asynchronous messages dispatched to [`LuaAsyncWorker`] so the `48 kHz` audio render loop
/// never touches or waits on the Lua VM.
pub enum LuaWorkerEvent {
    ReloadHooks(Vec<LuaHookScript>),
    TrackStarted(LuaTrackContext),
    DjConnected(String),
    DjDisconnected(String),
    Shutdown,
}

/// Non-blocking handle held by the audio engine to notify the dedicated Lua worker thread.
#[derive(Clone)]
pub struct LuaAsyncWorker {
    tx: SyncSender<LuaWorkerEvent>,
}

impl LuaAsyncWorker {
    pub fn spawn(initial_hooks: Vec<LuaHookScript>, limits: LuaSandboxLimits) -> Self {
        let (tx, rx) = mpsc::sync_channel::<LuaWorkerEvent>(64);
        thread::spawn(move || {
            let mut runtime = LuaStationRuntime::new(&initial_hooks, limits).ok();
            while let Ok(ev) = rx.recv() {
                match ev {
                    LuaWorkerEvent::ReloadHooks(new_hooks) => {
                        // Validate in staging first; keep last working runtime if new script fails!
                        if let Ok(new_rt) = LuaStationRuntime::new(&new_hooks, limits) {
                            runtime = Some(new_rt);
                        }
                    }
                    LuaWorkerEvent::TrackStarted(ctx) => {
                        if let Some(ref rt) = runtime {
                            rt.fire_event(
                                "on_track_start",
                                &format!("{} - {}", ctx.artist, ctx.title),
                            );
                        }
                    }
                    LuaWorkerEvent::DjConnected(dj) => {
                        if let Some(ref rt) = runtime {
                            let _ = rt.allow_dj_connect(&dj);
                        }
                    }
                    LuaWorkerEvent::DjDisconnected(dj) => {
                        if let Some(ref rt) = runtime {
                            rt.fire_event("on_dj_disconnect", &dj);
                        }
                    }
                    LuaWorkerEvent::Shutdown => break,
                }
            }
        });
        Self { tx }
    }

    /// Enqueues an event without blocking (`try_send`); drops notification if the bounded queue is full.
    pub fn notify_nonblocking(&self, ev: LuaWorkerEvent) {
        let _ = self.tx.try_send(ev);
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn preserves_six_azuracast_equivalent_hook_slots_in_order() {
        let names: Vec<&str> = LuaHookSlot::ORDERED.iter().map(|s| s.as_str()).collect();
        assert_eq!(
            names,
            vec![
                "top",
                "pre_playlists",
                "pre_live",
                "pre_crossfade",
                "main",
                "bottom"
            ]
        );
    }

    #[test]
    fn executes_ordered_hooks_and_rewrites_metadata_while_blocking_os_and_io() {
        let hooks = vec![
            LuaHookScript {
                slot: LuaHookSlot::Bottom,
                is_enabled: true,
                script_source: r#"
                    shostakovich.log("slot:bottom")
                    shostakovich.on_metadata(function(t)
                        return {
                            title = prefix .. t.title,
                            artist = t.artist,
                            album = t.album
                        }
                    end)
                "#
                .into(),
            },
            LuaHookScript {
                slot: LuaHookSlot::Top,
                is_enabled: true,
                script_source: r#"
                    assert(os == nil, "os must be stripped")
                    assert(io == nil, "io must be stripped")
                    assert(package == nil, "package must be stripped")
                    assert(require == nil, "require must be stripped")
                    assert(debug == nil, "debug must be stripped")
                    prefix = "[Live Hall] "
                    shostakovich.log("slot:top")
                "#
                .into(),
            },
        ];

        let rt = LuaStationRuntime::new(&hooks, LuaSandboxLimits::default())
            .expect("sandboxed Lua 5.4 runtime initialized");
        assert_eq!(rt.logs(), vec!["slot:top", "slot:bottom"]);

        let rewritten = rt.apply_on_metadata(&LuaTrackContext {
            title: "Symphony No. 7".into(),
            artist: "Shostakovich".into(),
            album: "Leningrad".into(),
            playlist: "Classical Rotation".into(),
        });
        assert_eq!(rewritten.title, "[Live Hall] Symphony No. 7");
    }

    #[test]
    fn aborts_infinite_loop_and_memory_bomb_gracefully_to_native_fallback() {
        // 1. Infinite CPU loop inside on_metadata -> aborted by instruction quota, returns native fallback!
        let cpu_bomb = vec![LuaHookScript {
            slot: LuaHookSlot::Main,
            is_enabled: true,
            script_source: r#"
                shostakovich.on_metadata(function(t)
                    while true do end
                end)
            "#
            .into(),
        }];
        let rt = LuaStationRuntime::new(
            &cpu_bomb,
            LuaSandboxLimits {
                max_memory_bytes: 2 * 1024 * 1024,
                max_instructions_per_call: 4_096,
                deadline_ms: 25,
            },
        )
        .expect("load callback");

        let orig = LuaTrackContext {
            title: "Celeste Aida".into(),
            artist: "Verdi".into(),
            album: "Aida".into(),
            playlist: "Opera".into(),
        };
        let fallback = rt.apply_on_metadata(&orig);
        assert_eq!(fallback, orig);

        // 2. Memory bomb at load time -> rejected by 1 MiB heap cap in staging validation!
        let mem_bomb = vec![LuaHookScript {
            slot: LuaHookSlot::Top,
            is_enabled: true,
            script_source: r#"
                local s = "1234567890123456"
                for i = 1, 30 do
                    s = s .. s
                end
            "#
            .into(),
        }];
        let err = LuaStationRuntime::validate_staging(
            &mem_bomb,
            LuaSandboxLimits {
                max_memory_bytes: 512 * 1024,
                max_instructions_per_call: 250_000,
                deadline_ms: 50,
            },
        );
        assert!(
            err.is_err(),
            "expected 512 KiB memory cap to reject string-doubling bomb"
        );
    }
}
