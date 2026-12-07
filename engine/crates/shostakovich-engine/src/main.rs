// SPDX-License-Identifier: GPL-3.0-only

#![forbid(unsafe_code)]

//! `shostakovich-engine` — Per-station real-time audio broadcast daemon.

use shostakovich_codecs::OutputCodec;
use shostakovich_dsp::{DspPreset, ENGINE_CHANNELS, ENGINE_SAMPLE_RATE_HZ};
use shostakovich_ipc::IPC_PROTOCOL_VERSION;
use shostakovich_lua::LuaSandboxLimits;
use std::env;
use std::process::ExitCode;

fn main() -> ExitCode {
    let args: Vec<String> = env::args().skip(1).collect();
    if args.iter().any(|a| a == "--version" || a == "-V") {
        println!(
            "shostakovich-engine {} (GPL-3.0-only, {} Hz {}ch, ipc v{}, outputs={:?})",
            env!("CARGO_PKG_VERSION"),
            ENGINE_SAMPLE_RATE_HZ,
            ENGINE_CHANNELS,
            IPC_PROTOCOL_VERSION,
            [OutputCodec::Mp3, OutputCodec::OggVorbis, OutputCodec::AacLc]
        );
        return ExitCode::SUCCESS;
    }

    if args.iter().any(|a| a == "--help" || a == "-h") {
        println!("Usage: shostakovich-engine --station <slug> --runtime-dir <path>");
        println!(
            "Defaults: preset={:?}, lua_max_mem={} MiB",
            DspPreset::Classical,
            LuaSandboxLimits::default().max_memory_bytes / (1024 * 1024)
        );
        return ExitCode::SUCCESS;
    }

    println!(
        "shostakovich-engine {} initialized ({} Hz {}ch float PCM, GPL-3.0-only)",
        env!("CARGO_PKG_VERSION"),
        ENGINE_SAMPLE_RATE_HZ,
        ENGINE_CHANNELS
    );
    ExitCode::SUCCESS
}
