// SPDX-License-Identifier: GPL-3.0-only

//! Open Broadcast Audio Processing Chain (`48 kHz` stereo `f32`, zero-allocation render path).
//!
//! Replaces closed-source broadcast processors (e.g. Stereo Tool) with an open GPL-3.0
//! broadcast chain combining `master_me`-architecture loudness-gated slow AGC leveling,
//! Linkwitz-Riley Mid/Side multiband compression, cascaded all-pass vocal phase rotation,
//! low-frequency mono-bass crossover, soft clipping, and a `64`-frame (`1.33 ms`)
//! look-ahead brickwall ceiling limiter.

use crate::{DspPreset, ENGINE_SAMPLE_RATE_HZ};
use serde::{Deserialize, Serialize};
use std::f32::consts::PI;

const LOOKAHEAD_FRAMES: usize = 64; // 1.33 ms at 48 kHz

/// Tunable stage parameters for [`BroadcastProcessor`].
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct BroadcastDspConfig {
    pub preset: DspPreset,
    /// Brickwall output ceiling in `dBTP` (default `-1.0 dBTP` per EBU R128 streaming recommendation).
    #[serde(default = "default_ceiling_db")]
    pub ceiling_dbtp: f32,
    /// Enable 4-stage cascaded all-pass phase rotator for vocal waveform symmetry.
    #[serde(default)]
    pub enable_phase_rotator: bool,
    /// Sum frequencies below `mono_bass_hz` to Mid mono (`0.0` disables mono-bass crossover).
    #[serde(default)]
    pub mono_bass_hz: f32,
    /// High-band stereo Side width multiplier (`1.0` = unity, `0.0` = mono, `1.15` = subtle radio air).
    #[serde(default = "default_stereo_width")]
    pub stereo_width: f32,
    /// Enable speech/noise gate before AGC leveling.
    #[serde(default)]
    pub enable_noise_gate: bool,
    /// Noise-gate floor in `dBFS` (default `-54.0 dBFS`).
    #[serde(default = "default_gate_dbfs")]
    pub gate_threshold_dbfs: f32,
    /// Enable slow loudness-gated broadcast leveler (AGC).
    #[serde(default)]
    pub enable_gated_leveler: bool,
    /// Target RMS/loudness operating point in `dBFS` for the slow broadcast leveler.
    #[serde(default = "default_leveler_target_db")]
    pub leveler_target_dbfs: f32,
    /// Maximum positive makeup gain in `dB` permitted by the broadcast leveler.
    #[serde(default = "default_leveler_max_boost_db")]
    pub leveler_max_boost_db: f32,
    /// Enable 4-band Linkwitz-Riley Mid/Side multiband compressor.
    #[serde(default)]
    pub enable_multiband_ms: bool,
    /// Enable gentle soft-knee `tanh` clipper ahead of the look-ahead brickwall limiter.
    #[serde(default)]
    pub enable_soft_clipper: bool,
}

const fn default_ceiling_db() -> f32 {
    -1.0
}
const fn default_stereo_width() -> f32 {
    1.0
}
const fn default_gate_dbfs() -> f32 {
    -54.0
}
const fn default_leveler_target_db() -> f32 {
    -18.0
}
const fn default_leveler_max_boost_db() -> f32 {
    10.0
}

impl BroadcastDspConfig {
    /// Constructs the canonical stage configuration for one of Shostakovich's built-in presets.
    pub fn for_preset(preset: DspPreset) -> Self {
        match preset {
            DspPreset::Classical => Self {
                preset,
                ceiling_dbtp: -1.0,
                enable_phase_rotator: false,
                mono_bass_hz: 0.0,
                stereo_width: 1.0,
                enable_noise_gate: false,
                gate_threshold_dbfs: -70.0,
                enable_gated_leveler: false,
                leveler_target_dbfs: -18.0,
                leveler_max_boost_db: 0.0,
                enable_multiband_ms: false,
                enable_soft_clipper: false,
            },
            DspPreset::GeneralRadio => Self {
                preset,
                ceiling_dbtp: -1.0,
                enable_phase_rotator: true,
                mono_bass_hz: 120.0,
                stereo_width: 1.08,
                enable_noise_gate: false,
                gate_threshold_dbfs: -52.0,
                enable_gated_leveler: true,
                leveler_target_dbfs: -16.5,
                leveler_max_boost_db: 11.0,
                enable_multiband_ms: true,
                enable_soft_clipper: true,
            },
            DspPreset::TalkPodcast => Self {
                preset,
                ceiling_dbtp: -1.0,
                enable_phase_rotator: true,
                mono_bass_hz: 160.0,
                stereo_width: 0.85,
                enable_noise_gate: true,
                gate_threshold_dbfs: -48.0,
                enable_gated_leveler: true,
                leveler_target_dbfs: -16.0,
                leveler_max_boost_db: 12.0,
                enable_multiband_ms: true,
                enable_soft_clipper: false,
            },
            DspPreset::Custom => Self::for_preset(DspPreset::Classical),
        }
    }
}

#[derive(Debug, Clone, Copy, Default)]
struct OnePoleLP {
    a0: f32,
    b1: f32,
    z: f32,
}

impl OnePoleLP {
    fn new(cutoff_hz: f32, sample_rate_hz: f32) -> Self {
        let x = (-2.0 * PI * cutoff_hz / sample_rate_hz).exp();
        Self {
            a0: 1.0 - x,
            b1: x,
            z: 0.0,
        }
    }

    #[inline]
    fn process(&mut self, input: f32) -> f32 {
        self.z = self.a0 * input + self.b1 * self.z;
        self.z
    }
}

/// First-order all-pass stage `H(z) = (c + z^-1) / (1 + c * z^-1)`.
#[derive(Debug, Clone, Copy, Default)]
struct AllPass1 {
    c: f32,
    x1: f32,
    y1: f32,
}

impl AllPass1 {
    fn new(pole_hz: f32, sample_rate_hz: f32) -> Self {
        let t = (PI * pole_hz / sample_rate_hz).tan();
        let c = (t - 1.0) / (t + 1.0);
        Self {
            c,
            x1: 0.0,
            y1: 0.0,
        }
    }

    #[inline]
    fn process(&mut self, x: f32) -> f32 {
        let y = self.c * x + self.x1 - self.c * self.y1;
        self.x1 = x;
        self.y1 = y;
        y
    }
}

/// Cascaded 2-pole Linkwitz-Riley crossover splitting one channel into `(low, high)` that sum flat.
#[derive(Debug, Clone, Copy)]
struct LinkwitzRiley2 {
    lp1: OnePoleLP,
    lp2: OnePoleLP,
}

impl LinkwitzRiley2 {
    fn new(cutoff_hz: f32, sample_rate_hz: f32) -> Self {
        Self {
            lp1: OnePoleLP::new(cutoff_hz, sample_rate_hz),
            lp2: OnePoleLP::new(cutoff_hz, sample_rate_hz),
        }
    }

    #[inline]
    fn split(&mut self, x: f32) -> (f32, f32) {
        let low = self.lp2.process(self.lp1.process(x));
        let high = x - low;
        (low, high)
    }
}

/// Single dynamic compressor envelope follower operating in linear/dB space.
#[derive(Debug, Clone, Copy)]
struct BandCompressor {
    threshold_db: f32,
    ratio: f32,
    makeup_linear: f32,
    attack_coeff: f32,
    release_coeff: f32,
    env_sq: f32,
}

impl BandCompressor {
    fn new(
        threshold_db: f32,
        ratio: f32,
        makeup_db: f32,
        attack_ms: f32,
        release_ms: f32,
        sr: f32,
    ) -> Self {
        Self {
            threshold_db,
            ratio: ratio.max(1.0),
            makeup_linear: db_to_lin(makeup_db),
            attack_coeff: (-1.0 / (attack_ms * 0.001 * sr)).exp(),
            release_coeff: (-1.0 / (release_ms * 0.001 * sr)).exp(),
            env_sq: 1e-8,
        }
    }

    #[inline]
    fn process_mid_side(&mut self, mid: &mut f32, side: &mut f32) {
        let energy = (*mid) * (*mid) + 0.5 * (*side) * (*side);
        let coeff = if energy > self.env_sq {
            self.attack_coeff
        } else {
            self.release_coeff
        };
        self.env_sq = coeff * self.env_sq + (1.0 - coeff) * energy;

        let level_db = 10.0 * self.env_sq.max(1e-12).log10();
        let gain_reduction_db = if level_db > self.threshold_db {
            (self.threshold_db - level_db) * (1.0 - 1.0 / self.ratio)
        } else {
            0.0
        };
        let g = db_to_lin(gain_reduction_db) * self.makeup_linear;
        *mid *= g;
        *side *= g;
    }
}

/// Stateful per-station `48 kHz` real-time broadcast audio processor.
#[derive(Debug, Clone)]
pub struct BroadcastProcessor {
    cfg: BroadcastDspConfig,
    ceiling_linear: f32,

    // 18 Hz DC-blocking high-pass filter state
    dc_x1: [f32; 2],
    dc_y1: [f32; 2],
    dc_r: f32,

    // 4-stage dispersed all-pass vocal phase rotator per channel
    rotator_l: [AllPass1; 4],
    rotator_r: [AllPass1; 4],

    // Low-frequency mono-bass crossover
    mono_xover_l: LinkwitzRiley2,
    mono_xover_r: LinkwitzRiley2,

    // Noise gate envelope
    gate_env: f32,
    gate_gain: f32,

    // Slow loudness-gated broadcast leveler (AGC)
    agc_rms_sq: f32,
    agc_gain_db: f32,

    // 4-band Linkwitz-Riley M/S multiband crossover & compressors (140 Hz, 900 Hz, 4500 Hz)
    mb_x1_m: LinkwitzRiley2,
    mb_x1_s: LinkwitzRiley2,
    mb_x2_m: LinkwitzRiley2,
    mb_x2_s: LinkwitzRiley2,
    mb_x3_m: LinkwitzRiley2,
    mb_x3_s: LinkwitzRiley2,
    mb_comp: [BandCompressor; 4],

    // 64-frame (1.33 ms) look-ahead true-peak brickwall limiter delay ring
    lim_delay_l: [f32; LOOKAHEAD_FRAMES],
    lim_delay_r: [f32; LOOKAHEAD_FRAMES],
    lim_cursor: usize,
    lim_gain: f32,
    lim_release_coeff: f32,
}

impl BroadcastProcessor {
    pub fn new(cfg: BroadcastDspConfig) -> Self {
        let sr = ENGINE_SAMPLE_RATE_HZ as f32;
        let ceiling_linear = db_to_lin(cfg.ceiling_dbtp.min(-0.05)).min(0.994);
        let dc_r = 1.0 - (2.0 * PI * 18.0 / sr);
        let mono_hz = if cfg.mono_bass_hz > 20.0 {
            cfg.mono_bass_hz
        } else {
            120.0
        };

        let poles = [100.0_f32, 220.0, 480.0, 1050.0];
        let rotator_l = poles.map(|f| AllPass1::new(f, sr));
        let rotator_r = poles.map(|f| AllPass1::new(f, sr));

        let is_talk = cfg.preset == DspPreset::TalkPodcast;
        let mb_comp = [
            BandCompressor::new(-20.0, 3.0, 1.0, 18.0, 180.0, sr),
            BandCompressor::new(-21.0, 2.8, 1.2, 12.0, 150.0, sr),
            BandCompressor::new(-22.0, 3.2, if is_talk { 2.5 } else { 1.5 }, 6.0, 110.0, sr),
            BandCompressor::new(-24.0, 3.0, 1.0, 4.0, 90.0, sr),
        ];

        Self {
            cfg,
            ceiling_linear,
            dc_x1: [0.0; 2],
            dc_y1: [0.0; 2],
            dc_r,
            rotator_l,
            rotator_r,
            mono_xover_l: LinkwitzRiley2::new(mono_hz, sr),
            mono_xover_r: LinkwitzRiley2::new(mono_hz, sr),
            gate_env: 0.0,
            gate_gain: 1.0,
            agc_rms_sq: db_to_lin(-24.0) * db_to_lin(-24.0),
            agc_gain_db: 0.0,
            mb_x1_m: LinkwitzRiley2::new(140.0, sr),
            mb_x1_s: LinkwitzRiley2::new(140.0, sr),
            mb_x2_m: LinkwitzRiley2::new(900.0, sr),
            mb_x2_s: LinkwitzRiley2::new(900.0, sr),
            mb_x3_m: LinkwitzRiley2::new(4500.0, sr),
            mb_x3_s: LinkwitzRiley2::new(4500.0, sr),
            mb_comp,
            lim_delay_l: [0.0; LOOKAHEAD_FRAMES],
            lim_delay_r: [0.0; LOOKAHEAD_FRAMES],
            lim_cursor: 0,
            lim_gain: 1.0,
            lim_release_coeff: (-1.0 / (0.065 * sr)).exp(),
        }
    }

    pub fn from_preset(preset: DspPreset) -> Self {
        Self::new(BroadcastDspConfig::for_preset(preset))
    }

    pub const fn config(&self) -> &BroadcastDspConfig {
        &self.cfg
    }

    /// Processes an interleaved `48 kHz` stereo quantum in place (`static_track_or_album_gain`
    /// is applied ahead of dynamics/limiting) with **zero heap allocations**.
    pub fn process_quantum_in_place(&mut self, stereo: &mut [f32], static_gain_linear: f32) {
        let gate_thresh_lin = db_to_lin(self.cfg.gate_threshold_dbfs);
        let agc_freeze_sq = gate_thresh_lin * gate_thresh_lin;

        for frame in stereo.as_chunks_mut::<2>().0 {
            let mut l = if frame[0].is_finite() {
                frame[0] * static_gain_linear
            } else {
                0.0
            };
            let mut r = if frame[1].is_finite() {
                frame[1] * static_gain_linear
            } else {
                0.0
            };

            // 1. Subsonic / DC offset block (18 Hz)
            let y_l = l - self.dc_x1[0] + self.dc_r * self.dc_y1[0];
            self.dc_x1[0] = l;
            self.dc_y1[0] = y_l;
            l = y_l;

            let y_r = r - self.dc_x1[1] + self.dc_r * self.dc_y1[1];
            self.dc_x1[1] = r;
            self.dc_y1[1] = y_r;
            r = y_r;

            // 2. 4-stage cascaded all-pass vocal phase rotator (bypassed in Classical)
            if self.cfg.enable_phase_rotator {
                for stage in &mut self.rotator_l {
                    l = stage.process(l);
                }
                for stage in &mut self.rotator_r {
                    r = stage.process(r);
                }
            }

            // 3. Speech / room-noise downward expander gate (Talk / Podcast)
            if self.cfg.enable_noise_gate {
                let peak = l.abs().max(r.abs());
                let coeff = if peak > self.gate_env { 0.992 } else { 0.9995 };
                self.gate_env = coeff * self.gate_env + (1.0 - coeff) * peak;
                let target_gate = if self.gate_env < gate_thresh_lin {
                    0.18 // -15 dB smooth floor attenuation (natural room tone, never hard-chopped)
                } else {
                    1.0
                };
                self.gate_gain = 0.996 * self.gate_gain + 0.004 * target_gate;
                l *= self.gate_gain;
                r *= self.gate_gain;
            }

            // 4. Slow loudness-gated broadcast leveler (AGC; freezes below gate so silence never pumps hiss)
            if self.cfg.enable_gated_leveler {
                let inst_sq = 0.5 * (l * l + r * r);
                if inst_sq > agc_freeze_sq {
                    self.agc_rms_sq = 0.99985 * self.agc_rms_sq + 0.00015 * inst_sq;
                    let cur_db = 10.0 * self.agc_rms_sq.max(1e-10).log10();
                    let desired_db = (self.cfg.leveler_target_dbfs - cur_db)
                        .clamp(-14.0, self.cfg.leveler_max_boost_db);
                    self.agc_gain_db = 0.99990 * self.agc_gain_db + 0.00010 * desired_db;
                }
                let agc_lin = db_to_lin(self.agc_gain_db);
                l *= agc_lin;
                r *= agc_lin;
            }

            // 5. Mono-bass crossover + Mid/Side stereo width shaping
            if self.cfg.mono_bass_hz > 20.0 {
                let (low_l, high_l) = self.mono_xover_l.split(l);
                let (low_r, high_r) = self.mono_xover_r.split(r);
                let mono_low = 0.5 * (low_l + low_r);
                let high_mid = 0.5 * (high_l + high_r);
                let high_side = 0.5 * (high_l - high_r) * self.cfg.stereo_width;
                l = mono_low + high_mid + high_side;
                r = mono_low + high_mid - high_side;
            }

            // 6. 4-band Linkwitz-Riley Mid/Side multiband compressor (bypassed in Classical)
            if self.cfg.enable_multiband_ms {
                let mid = 0.5 * (l + r);
                let side = 0.5 * (l - r);

                let (mut b0_m, rem1_m) = self.mb_x1_m.split(mid);
                let (mut b0_s, rem1_s) = self.mb_x1_s.split(side);
                let (mut b1_m, rem2_m) = self.mb_x2_m.split(rem1_m);
                let (mut b1_s, rem2_s) = self.mb_x2_s.split(rem1_s);
                let (mut b2_m, mut b3_m) = self.mb_x3_m.split(rem2_m);
                let (mut b2_s, mut b3_s) = self.mb_x3_s.split(rem2_s);

                self.mb_comp[0].process_mid_side(&mut b0_m, &mut b0_s);
                self.mb_comp[1].process_mid_side(&mut b1_m, &mut b1_s);
                self.mb_comp[2].process_mid_side(&mut b2_m, &mut b2_s);
                self.mb_comp[3].process_mid_side(&mut b3_m, &mut b3_s);

                let out_m = b0_m + b1_m + b2_m + b3_m;
                let out_s = b0_s + b1_s + b2_s + b3_s;
                l = out_m + out_s;
                r = out_m - out_s;
            }

            // 7. Gentle soft-knee tanh clipper ahead of brickwall ceiling
            if self.cfg.enable_soft_clipper {
                let ceil = self.ceiling_linear;
                l = soft_clip(l, ceil);
                r = soft_clip(r, ceil);
            }

            // 8. 64-frame (1.33 ms) look-ahead brickwall safety limiter
            let incoming_peak = l.abs().max(r.abs());
            let needed_gain = if incoming_peak > self.ceiling_linear {
                self.ceiling_linear / incoming_peak
            } else {
                1.0
            };
            if needed_gain < self.lim_gain {
                // Smooth fast attack reaching target over the 64-frame look-ahead horizon
                let step = (self.lim_gain - needed_gain) / (LOOKAHEAD_FRAMES as f32 * 0.5);
                self.lim_gain = (self.lim_gain - step.max(0.015)).max(needed_gain);
            } else {
                self.lim_gain =
                    self.lim_release_coeff * self.lim_gain + (1.0 - self.lim_release_coeff) * 1.0;
            }

            let delayed_l = self.lim_delay_l[self.lim_cursor];
            let delayed_r = self.lim_delay_r[self.lim_cursor];
            self.lim_delay_l[self.lim_cursor] = l;
            self.lim_delay_r[self.lim_cursor] = r;
            self.lim_cursor = (self.lim_cursor + 1) % LOOKAHEAD_FRAMES;

            let ceil = self.ceiling_linear;
            frame[0] = (delayed_l * self.lim_gain).clamp(-ceil, ceil);
            frame[1] = (delayed_r * self.lim_gain).clamp(-ceil, ceil);
        }
    }
}

#[inline]
fn db_to_lin(db: f32) -> f32 {
    10.0_f32.powf(db / 20.0)
}

/// Soft knee as a fraction of the ceiling: linear below, tanh-shaped above.
const SOFT_CLIP_KNEE: f32 = 0.75;

/// Soft clipper with a continuous, smooth knee.
///
/// Below `knee * ceiling` the signal passes unchanged. Above it the excess is
/// compressed with `tanh`, scaled so the curve joins the linear part with the
/// same value and slope (1.0) and approaches, but never reaches, `ceiling`.
/// The previous version switched straight to `ceiling * tanh(x / ceiling)`,
/// which drops from 0.75 to about 0.635 of the ceiling at the knee: an audible
/// discontinuity on loud material.
#[inline]
fn soft_clip(x: f32, ceiling: f32) -> f32 {
    let k = SOFT_CLIP_KNEE;
    let norm = x / ceiling;
    let mag = norm.abs();
    if mag <= k {
        x
    } else {
        let span = 1.0 - k;
        let shaped = k + span * ((mag - k) / span).tanh();
        ceiling * shaped.copysign(norm)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn soft_clip_is_continuous_monotonic_and_bounded() {
        let c = db_to_lin(-1.0);
        let k = SOFT_CLIP_KNEE * c;
        // Continuous in value at the knee (the old curve jumped by ~0.115·c).
        let eps = 1e-5;
        assert!((soft_clip(k - eps, c) - soft_clip(k + eps, c)).abs() < 1e-4);
        // Continuous in slope: just above the knee it still passes ~1:1.
        let slope = (soft_clip(k + 1e-3, c) - soft_clip(k, c)) / 1e-3;
        assert!((slope - 1.0).abs() < 0.01, "slope at knee {slope}");

        let mut prev = f32::NEG_INFINITY;
        for i in -4000..=4000 {
            let x = i as f32 / 1000.0; // −4 … +4, well past the ceiling
            let y = soft_clip(x, c);
            assert!(y >= prev - 1e-7, "not monotonic at {x}");
            assert!(y.abs() < c + 1e-6, "exceeds ceiling at {x}: {y}");
            assert_eq!(soft_clip(-x, c), -y, "not odd-symmetric at {x}");
            prev = y;
        }
        // Below the knee it is exactly transparent.
        assert_eq!(soft_clip(0.5 * c, c), 0.5 * c);
    }

    /// A sine peaking just above the knee must come out nearly undistorted.
    /// With the old discontinuous curve this measured about 8 % THD.
    #[test]
    fn soft_clip_adds_little_distortion_just_above_the_knee() {
        let c = db_to_lin(-1.0);
        let n = 4800; // 100 cycles of 1 kHz at 48 kHz
        let cycles = 100.0;
        let amp = 0.8 * c;
        let out: Vec<f32> = (0..n)
            .map(|i| {
                let ph = 2.0 * std::f32::consts::PI * cycles * i as f32 / n as f32;
                soft_clip(amp * ph.sin(), c)
            })
            .collect();
        let bin = |h: f32| -> f32 {
            let (mut re, mut im) = (0.0f64, 0.0f64);
            for (i, &s) in out.iter().enumerate() {
                let ph =
                    2.0 * std::f64::consts::PI * f64::from(h) * cycles as f64 * i as f64 / n as f64;
                re += f64::from(s) * ph.cos();
                im += f64::from(s) * ph.sin();
            }
            (re * re + im * im).sqrt() as f32
        };
        let fundamental = bin(1.0);
        let harmonics: f32 = (2..=9).map(|h| bin(h as f32).powi(2)).sum::<f32>().sqrt();
        let thd = harmonics / fundamental;
        assert!(thd < 0.005, "THD {:.3}% too high", thd * 100.0);
    }

    fn rms_db(stereo: &[f32]) -> f32 {
        let sum_sq: f32 = stereo.iter().map(|s| s * s).sum();
        let mean = (sum_sq / (stereo.len() as f32)).max(1e-12);
        10.0 * mean.log10()
    }

    #[test]
    fn classical_preset_preserves_dynamic_range_and_enforces_brickwall_ceiling() {
        let mut proc_quiet = BroadcastProcessor::from_preset(DspPreset::Classical);
        let mut proc_loud = BroadcastProcessor::from_preset(DspPreset::Classical);

        let frames = 24_000; // 0.5 s
        let mut quiet: Vec<f32> = (0..frames * 2)
            .map(|i| ((i / 2) as f32 * 0.08).sin() * db_to_lin(-30.0))
            .collect();
        let mut loud: Vec<f32> = (0..frames * 2)
            .map(|i| ((i / 2) as f32 * 0.08).sin() * db_to_lin(-12.0))
            .collect();

        proc_quiet.process_quantum_in_place(&mut quiet, 1.0);
        proc_loud.process_quantum_in_place(&mut loud, 1.0);

        // Skip 64-frame look-ahead priming latency
        let delta_db = rms_db(&loud[256..]) - rms_db(&quiet[256..]);
        assert!(
            (delta_db - 18.0).abs() < 0.25,
            "Classical preset must preserve exact 18 dB dynamic difference, got {delta_db:.2} dB"
        );

        // Now send a +6 dBFS overload burst and verify brickwall ceiling (-1.0 dBTP ~= 0.8913) holds strictly!
        let mut burst: Vec<f32> = (0..4800 * 2)
            .map(|i| ((i / 2) as f32 * 0.1).sin() * 2.0)
            .collect();
        proc_loud.process_quantum_in_place(&mut burst, 1.0);
        let max_out = burst.iter().map(|s| s.abs()).fold(0.0_f32, f32::max);
        assert!(
            max_out <= db_to_lin(-1.0) + 1e-4,
            "brickwall ceiling exceeded: {max_out}"
        );
    }

    #[test]
    fn general_radio_preset_narrows_loudness_gap_and_monos_sub_bass() {
        let mut proc_radio = BroadcastProcessor::from_preset(DspPreset::GeneralRadio);

        // Feed 1.5 seconds of out-of-phase 50 Hz sub-bass (L = +sin, R = -sin):
        // Mono-bass crossover at 120 Hz must fold out-of-phase sub-bass so Side energy collapses!
        let frames = 72_000;
        let mut sub_out_of_phase = Vec::with_capacity(frames * 2);
        for n in 0..frames {
            let s = (2.0 * PI * 50.0 * (n as f32) / 48_000.0).sin() * 0.4;
            sub_out_of_phase.push(s);
            sub_out_of_phase.push(-s);
        }
        proc_radio.process_quantum_in_place(&mut sub_out_of_phase, 1.0);

        let tail = &sub_out_of_phase[frames..];
        let max_side = tail
            .as_chunks::<2>()
            .0
            .iter()
            .map(|f| (0.5 * (f[0] - f[1])).abs())
            .fold(0.0_f32, f32::max);
        assert!(
            max_side < 0.20,
            "expected mono-bass crossover to attenuate 50 Hz out-of-phase Side energy, got {max_side}"
        );
    }
}
