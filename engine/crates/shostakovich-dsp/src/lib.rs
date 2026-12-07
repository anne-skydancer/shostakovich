// SPDX-License-Identifier: GPL-3.0-only

#![forbid(unsafe_code)]

//! Core `48 kHz` stereo `f32` audio domain, open broadcast DSP preset contracts
//! (`master_me` + native stages), BS.1770 album-level static gain, and the
//! 2-airing clipped-file quarantine policy.

/// Fixed internal engine sample rate in Hz.
pub const ENGINE_SAMPLE_RATE_HZ: u32 = 48_000;

/// Fixed internal channel count (Left, Right).
pub const ENGINE_CHANNELS: usize = 2;

/// Maximum times a file flagged as digitally clipped may air before leaving rotation.
pub const MAX_CLIPPED_AIRINGS: u16 = 2;

/// Built-in station broadcast processing presets.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum DspPreset {
    /// Dynamic-range preserving: single BS.1770 album-level gain across movements
    /// plus transparent true-peak brickwall ceiling only.
    Classical,
    /// Full open broadcast chain (`master_me` gated leveler, mono-bass crossover,
    /// phase rotator, 8-band M/S compressor, clipper, and true-peak limiter).
    GeneralRadio,
    /// Speech gate, voice EQ, phase rotator, leveler, and brickwall limiter.
    TalkPodcast,
    /// Lua/operator-customized stage graph.
    Custom,
}

/// Evaluates whether a track is eligible to air under the DRM and 2-play clipping rules.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum TrackEligibility {
    /// Track is clean and eligible for normal playback.
    Playable,
    /// Track is flagged clipped but still within the 2-airing allowance (`next_count` in `1..=2`).
    PlayableClippedWarning { next_count: u16 },
    /// Track is locked with DRM/encryption and must never enter rotation.
    SkipEncrypted,
    /// Track has already aired 2 times while flagged clipped and is quarantined for operator review.
    QuarantinedClipped,
}

/// Determines playback eligibility for a candidate track before decoding begins.
pub const fn evaluate_track_eligibility(
    is_encrypted: bool,
    is_clipped: bool,
    clipped_play_count: u16,
) -> TrackEligibility {
    if is_encrypted {
        return TrackEligibility::SkipEncrypted;
    }
    if is_clipped {
        if clipped_play_count >= MAX_CLIPPED_AIRINGS {
            return TrackEligibility::QuarantinedClipped;
        }
        return TrackEligibility::PlayableClippedWarning {
            next_count: clipped_play_count + 1,
        };
    }
    TrackEligibility::Playable
}

/// Computes linear static gain from target LUFS and measured album/track LUFS.
/// For `Classical`, `album_lufs` takes precedence so multi-movement symphonies
/// maintain exact inter-movement dynamic relationships (`pp` to `fff`).
pub fn compute_static_gain_linear(
    preset: DspPreset,
    target_lufs: f32,
    track_lufs: Option<f32>,
    album_lufs: Option<f32>,
) -> f32 {
    let measured = match preset {
        DspPreset::Classical => album_lufs.or(track_lufs),
        _ => track_lufs.or(album_lufs),
    };
    match measured {
        Some(m) if m.is_finite() => {
            let delta_db = (target_lufs - m).clamp(-24.0, 18.0);
            10.0_f32.powf(delta_db / 20.0)
        }
        _ => 1.0,
    }
}

/// Applies static gain and a safety brickwall ceiling (`ceiling_linear <= 1.0`) in place
/// without heap allocation.
pub fn apply_gain_and_ceiling_in_place(interleaved_stereo: &mut [f32], gain: f32, ceiling: f32) {
    let lim = ceiling.abs().min(1.0);
    for sample in interleaved_stereo.iter_mut() {
        *sample = (*sample * gain).clamp(-lim, lim);
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn enforces_two_airing_clipped_quarantine_and_drm_skip() {
        assert_eq!(
            evaluate_track_eligibility(true, false, 0),
            TrackEligibility::SkipEncrypted
        );
        assert_eq!(
            evaluate_track_eligibility(false, true, 0),
            TrackEligibility::PlayableClippedWarning { next_count: 1 }
        );
        assert_eq!(
            evaluate_track_eligibility(false, true, 1),
            TrackEligibility::PlayableClippedWarning { next_count: 2 }
        );
        assert_eq!(
            evaluate_track_eligibility(false, true, 2),
            TrackEligibility::QuarantinedClipped
        );
    }

    #[test]
    fn classical_preset_prefers_album_lufs_over_track_lufs() {
        let g = compute_static_gain_linear(DspPreset::Classical, -18.0, Some(-28.0), Some(-18.0));
        assert!((g - 1.0).abs() < 1e-5);
    }
}
