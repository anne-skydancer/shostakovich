// SPDX-License-Identifier: GPL-3.0-only

#![forbid(unsafe_code)]

//! Lua 5.4 scripting contracts replacing Liquidsoap.
//!
//! Enforces the core rule: Lua describes graph topology and decides at asynchronous
//! event points under strict memory and instruction budgets, and never runs on the
//! `48 kHz` audio render thread.

/// Six custom script insertion slots matching AzuraCast's configuration layout.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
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

/// Resource bounds applied to each station's sandboxed Lua 5.4 VM (`mlua`).
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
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
}
