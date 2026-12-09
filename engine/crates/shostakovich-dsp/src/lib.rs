// SPDX-License-Identifier: GPL-3.0-only

#![forbid(unsafe_code)]

//! Core `48 kHz` stereo `f32` audio domain, open broadcast DSP chains (`processor`),
//! ITU-R BS.1770-4 / EBU R128 track & album loudness metering (`bs1770`),
//! stateful fractional stereo resampling, and the 2-airing clipped-file quarantine policy.

pub mod bs1770;
pub mod processor;

use serde::{Deserialize, Serialize};

/// Fixed internal engine sample rate in Hz.
pub const ENGINE_SAMPLE_RATE_HZ: u32 = 48_000;

/// Fixed internal channel count (Left, Right).
pub const ENGINE_CHANNELS: usize = 2;

/// Standard real-time render quantum: 1152 stereo frames (24 ms at 48 kHz, matching 1 MP3 frame).
pub const RENDER_QUANTUM_FRAMES: usize = 1152;

/// Maximum times a file flagged as digitally clipped may air before leaving rotation.
pub const MAX_CLIPPED_AIRINGS: u16 = 2;

/// Built-in station broadcast processing presets.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize, Default)]
#[serde(rename_all = "snake_case")]
pub enum DspPreset {
    /// Dynamic-range preserving: single BS.1770 album-level gain across movements
    /// plus transparent true-peak brickwall ceiling only.
    #[default]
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
        let v = if sample.is_finite() {
            *sample * gain
        } else {
            0.0
        };
        *sample = v.clamp(-lim, lim);
    }
}

/// Converts arbitrary-channel interleaved PCM (`1..=N` channels) into interleaved stereo `(L, R)`.
pub fn upmix_or_downmix_to_stereo(input: &[f32], channels: usize, out_stereo: &mut Vec<f32>) {
    out_stereo.clear();
    if channels == 0 || input.is_empty() {
        return;
    }
    let frames = input.len() / channels;
    out_stereo.reserve(frames * 2);
    match channels {
        1 => {
            for &s in &input[..frames] {
                out_stereo.push(s);
                out_stereo.push(s);
            }
        }
        2 => {
            out_stereo.extend_from_slice(&input[..frames * 2]);
        }
        _ => {
            for frame in input.chunks_exact(channels) {
                // Standard ITU fold-down when >2 channels: L + 0.707*C, R + 0.707*C
                let c = if channels >= 3 {
                    frame[2] * 0.70710677
                } else {
                    0.0
                };
                out_stereo.push((frame[0] + c) * 0.70710677);
                out_stereo.push((frame[1] + c) * 0.70710677);
            }
        }
    }
}

/// Stateful 4-point Catmull-Rom / Hermite stereo resampler converting arbitrary
/// input sample rates (e.g. `44_100`, `22_050`, `96_000` Hz) to `48_000` Hz stereo.
#[derive(Debug, Clone)]
pub struct StereoResampler {
    in_rate: u32,
    out_rate: u32,
    step: f64,
    phase: f64,
    hist: [[f32; 2]; 4],
    primed: usize,
}

impl StereoResampler {
    /// Creates a new stereo resampler targeting `out_rate` Hz (typically `48_000`).
    pub fn new(in_rate: u32, out_rate: u32) -> Self {
        let safe_in = in_rate.max(1);
        let safe_out = out_rate.max(1);
        Self {
            in_rate: safe_in,
            out_rate: safe_out,
            step: f64::from(safe_in) / f64::from(safe_out),
            phase: 0.0,
            hist: [[0.0; 2]; 4],
            primed: 0,
        }
    }

    /// Processes interleaved stereo input frames and appends `out_rate` interleaved stereo frames to `out`.
    pub fn process(&mut self, in_stereo: &[f32], out: &mut Vec<f32>) {
        if self.in_rate == self.out_rate {
            out.extend_from_slice(in_stereo);
            return;
        }

        for frame in in_stereo.as_chunks::<2>().0 {
            self.hist[0] = self.hist[1];
            self.hist[1] = self.hist[2];
            self.hist[2] = self.hist[3];
            self.hist[3] = [frame[0], frame[1]];
            self.primed = (self.primed + 1).min(4);

            if self.primed < 4 {
                continue;
            }

            while self.phase < 1.0 {
                let t = self.phase as f32;
                let l = hermite4(
                    t,
                    self.hist[0][0],
                    self.hist[1][0],
                    self.hist[2][0],
                    self.hist[3][0],
                );
                let r = hermite4(
                    t,
                    self.hist[0][1],
                    self.hist[1][1],
                    self.hist[2][1],
                    self.hist[3][1],
                );
                out.push(l);
                out.push(r);
                self.phase += self.step;
            }
            self.phase -= 1.0;
        }
    }
}

#[inline]
fn hermite4(frac: f32, ym1: f32, y0: f32, y1: f32, y2: f32) -> f32 {
    let c0 = y0;
    let c1 = 0.5 * (y1 - ym1);
    let c2 = ym1 - 2.5 * y0 + 2.0 * y1 - 0.5 * y2;
    let c3 = 0.5 * (y2 - ym1) + 1.5 * (y0 - y1);
    ((c3 * frac + c2) * frac + c1) * frac + c0
}

/// Scans decoded stereo `f32` samples for severe digital clipping runs (`>= 3` consecutive
/// samples at `|s| >= 0.9999`), returning `(peak_dbfs, is_clipped)`.
pub fn analyze_peak_and_clipping(interleaved_stereo: &[f32]) -> (f32, bool) {
    let mut max_abs: f32 = 0.0;
    let mut clip_run: usize = 0;
    let mut is_clipped = false;

    for &s in interleaved_stereo {
        let a = if s.is_finite() { s.abs() } else { 0.0 };
        if a > max_abs {
            max_abs = a;
        }
        if a >= 0.9999 {
            clip_run += 1;
            if clip_run >= 6 {
                // >= 3 stereo frames pegged at full scale
                is_clipped = true;
            }
        } else {
            clip_run = 0;
        }
    }

    let peak_dbfs = if max_abs > 1e-9 {
        20.0 * max_abs.log10()
    } else {
        -120.0
    };
    (peak_dbfs, is_clipped)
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

    #[test]
    fn resamples_44100_to_48000_close_to_expected_ratio() {
        let mut rs = StereoResampler::new(44_100, 48_000);
        let in_frames = 44_100;
        let input: Vec<f32> = (0..in_frames * 2)
            .map(|i| ((i / 2) as f32 * 0.05).sin() * 0.5)
            .collect();
        let mut out = Vec::new();
        rs.process(&input, &mut out);
        let out_frames = out.len() / 2;
        assert!(
            (47_990..=48_010).contains(&out_frames),
            "unexpected resampled frame count: {out_frames}"
        );
    }
}
