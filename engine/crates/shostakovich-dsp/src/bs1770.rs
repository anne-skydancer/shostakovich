// SPDX-License-Identifier: GPL-3.0-only

//! ITU-R BS.1770-4 / EBU R128 integrated loudness (`LUFS`), loudness range (`LRA`),
//! 4x-oversampled inter-sample True Peak (`dBTP`), and album-level loudness aggregation
//! at `48_000 Hz` stereo.

/// 400 ms gating block size at 48 kHz (19,200 stereo frames).
const BLOCK_FRAMES_48K: usize = 19_200;

/// 100 ms hop size at 48 kHz (75% overlap = 4,800 stereo frames).
const STEP_FRAMES_48K: usize = 4_800;

/// Number of 100 ms sub-windows per 400 ms gating block.
const SUBWINDOWS_PER_BLOCK: usize = BLOCK_FRAMES_48K / STEP_FRAMES_48K; // 4

/// Absolute loudness gate threshold (`Gamma_a = -70.0 LUFS` per ITU-R BS.1770-4 §2.2).
const ABSOLUTE_GATE_LUFS: f64 = -70.0;

/// Direct Form II Transposed double-precision biquad filter.
#[derive(Debug, Clone, Copy)]
struct Biquad64 {
    b0: f64,
    b1: f64,
    b2: f64,
    a1: f64,
    a2: f64,
    z1: f64,
    z2: f64,
}

impl Biquad64 {
    /// Stage 1 of ITU-R BS.1770-4 K-weighting at `48 kHz`: acoustic head high-shelf pre-filter
    /// (exact coefficients from ITU-R BS.1770-4 Table 1).
    const fn k_weight_stage1_48k() -> Self {
        Self {
            b0: 1.53512485958697,
            b1: -2.69169618940638,
            b2: 1.19839281085285,
            a1: -1.69065929318241,
            a2: 0.73248077421585,
            z1: 0.0,
            z2: 0.0,
        }
    }

    /// Stage 2 of ITU-R BS.1770-4 K-weighting at `48 kHz`: RLB high-pass weighting filter
    /// (exact coefficients from ITU-R BS.1770-4 Table 2).
    const fn k_weight_stage2_48k() -> Self {
        Self {
            b0: 1.0,
            b1: -2.0,
            b2: 1.0,
            a1: -1.99004745483398,
            a2: 0.99007225036621,
            z1: 0.0,
            z2: 0.0,
        }
    }

    #[inline]
    fn process(&mut self, x: f64) -> f64 {
        let y = self.b0 * x + self.z1;
        self.z1 = self.b1 * x - self.a1 * y + self.z2;
        self.z2 = self.b2 * x - self.a2 * y;
        y
    }
}

/// Complete offline ITU-R BS.1770-4 measurement for a single decoded `48 kHz` stereo track.
#[derive(Debug, Clone, PartialEq)]
pub struct LoudnessMeasurement {
    /// Integrated gated loudness in `LUFS` (`None` if track is shorter than 400 ms or pure silence below -70 LUFS).
    pub integrated_lufs: Option<f32>,
    /// Approximate EBU Tech 3342 Loudness Range (`LRA`) in `LU`.
    pub loudness_range_lu: Option<f32>,
    /// 4x-oversampled inter-sample True Peak in `dBTP` (`-120.0` for digital silence).
    pub true_peak_dbfs: f32,
    /// Whether `>= 3` consecutive stereo frames were pegged at digital full scale (`|s| >= 0.9999`).
    pub is_clipped: bool,
    /// Total stereo frames analyzed at `48 kHz`.
    pub duration_frames_48k: u64,
    /// Gating block power sums (`z_L + z_R`) retained for exact multi-movement album aggregation.
    pub(crate) block_powers: Vec<f64>,
}

/// Streaming ITU-R BS.1770-4 loudness, true-peak, and digital-clipping analyzer for `48 kHz` stereo `f32`.
#[derive(Debug, Clone)]
pub struct Bs1770Meter {
    s1_l: Biquad64,
    s2_l: Biquad64,
    s1_r: Biquad64,
    s2_r: Biquad64,

    // Rolling 100 ms sub-window energy accumulator
    subwin_frames: usize,
    subwin_energy_sum: f64,
    subwindows: [f64; SUBWINDOWS_PER_BLOCK],
    subwin_count: usize,
    block_powers: Vec<f64>,

    // 4-point history per channel for 4x inter-sample True Peak reconstruction
    tp_hist_l: [f32; 4],
    tp_hist_r: [f32; 4],
    tp_primed: usize,
    max_true_peak_linear: f32,

    // Consecutive full-scale clipping detector
    clip_run_samples: usize,
    is_clipped: bool,
    total_frames: u64,
}

impl Default for Bs1770Meter {
    fn default() -> Self {
        Self::new()
    }
}

impl Bs1770Meter {
    pub const fn new() -> Self {
        Self {
            s1_l: Biquad64::k_weight_stage1_48k(),
            s2_l: Biquad64::k_weight_stage2_48k(),
            s1_r: Biquad64::k_weight_stage1_48k(),
            s2_r: Biquad64::k_weight_stage2_48k(),
            subwin_frames: 0,
            subwin_energy_sum: 0.0,
            subwindows: [0.0; SUBWINDOWS_PER_BLOCK],
            subwin_count: 0,
            block_powers: Vec::new(),
            tp_hist_l: [0.0; 4],
            tp_hist_r: [0.0; 4],
            tp_primed: 0,
            max_true_peak_linear: 0.0,
            clip_run_samples: 0,
            is_clipped: false,
            total_frames: 0,
        }
    }

    /// Feeds interleaved `48 kHz` stereo `f32` PCM samples into the meter.
    pub fn push_interleaved_48k_stereo(&mut self, samples: &[f32]) {
        for frame in samples.as_chunks::<2>().0 {
            let l = if frame[0].is_finite() { frame[0] } else { 0.0 };
            let r = if frame[1].is_finite() { frame[1] } else { 0.0 };

            // 1. Sample peak & consecutive full-scale digital clipping check
            for s in [l, r] {
                let a = s.abs();
                if a > self.max_true_peak_linear {
                    self.max_true_peak_linear = a;
                }
                if a >= 0.9999 {
                    self.clip_run_samples += 1;
                    if self.clip_run_samples >= 6 {
                        self.is_clipped = true;
                    }
                } else {
                    self.clip_run_samples = 0;
                }
            }

            // 2. 4x inter-sample True Peak check (quarter-sample phases 0.25, 0.50, 0.75)
            self.tp_hist_l = [self.tp_hist_l[1], self.tp_hist_l[2], self.tp_hist_l[3], l];
            self.tp_hist_r = [self.tp_hist_r[1], self.tp_hist_r[2], self.tp_hist_r[3], r];
            self.tp_primed = (self.tp_primed + 1).min(4);
            if self.tp_primed == 4 {
                for frac in [0.25_f32, 0.50_f32, 0.75_f32] {
                    let ipl = cubic_interp(
                        frac,
                        self.tp_hist_l[0],
                        self.tp_hist_l[1],
                        self.tp_hist_l[2],
                        self.tp_hist_l[3],
                    )
                    .abs();
                    let ipr = cubic_interp(
                        frac,
                        self.tp_hist_r[0],
                        self.tp_hist_r[1],
                        self.tp_hist_r[2],
                        self.tp_hist_r[3],
                    )
                    .abs();
                    if ipl > self.max_true_peak_linear {
                        self.max_true_peak_linear = ipl;
                    }
                    if ipr > self.max_true_peak_linear {
                        self.max_true_peak_linear = ipr;
                    }
                }
            }

            // 3. Two-stage K-weighting + 100 ms sub-window energy accumulation (G_L = 1.0, G_R = 1.0)
            let kw_l = self.s2_l.process(self.s1_l.process(f64::from(l)));
            let kw_r = self.s2_r.process(self.s1_r.process(f64::from(r)));
            self.subwin_energy_sum += kw_l * kw_l + kw_r * kw_r;
            self.subwin_frames += 1;
            self.total_frames += 1;

            if self.subwin_frames == STEP_FRAMES_48K {
                let sub_mean_power = self.subwin_energy_sum / (STEP_FRAMES_48K as f64);
                self.subwin_energy_sum = 0.0;
                self.subwin_frames = 0;

                self.subwindows.copy_within(1..SUBWINDOWS_PER_BLOCK, 0);
                self.subwindows[SUBWINDOWS_PER_BLOCK - 1] = sub_mean_power;
                self.subwin_count += 1;

                if self.subwin_count >= SUBWINDOWS_PER_BLOCK {
                    let block_power =
                        self.subwindows.iter().sum::<f64>() / (SUBWINDOWS_PER_BLOCK as f64);
                    self.block_powers.push(block_power);
                }
            }
        }
    }

    /// Finalizes the track measurement. For tracks shorter than `400 ms` that still carry
    /// non-zero K-weighted energy, evaluates single-window ungated energy so short test cues
    /// or jingles still receive a valid loudness figure.
    pub fn finish(mut self) -> LoudnessMeasurement {
        if self.block_powers.is_empty() && self.total_frames > 0 {
            let total_sub_energy: f64 = self.subwindows.iter().sum::<f64>()
                * (STEP_FRAMES_48K as f64)
                + self.subwin_energy_sum;
            let short_power = total_sub_energy / (self.total_frames as f64);
            if short_power > 0.0 {
                self.block_powers.push(short_power);
            }
        }

        let integrated_lufs = compute_gated_lufs(&self.block_powers);
        let loudness_range_lu = compute_loudness_range_lu(&self.block_powers);
        let true_peak_dbfs = if self.max_true_peak_linear > 1e-9 {
            20.0 * self.max_true_peak_linear.log10()
        } else {
            -120.0
        };

        LoudnessMeasurement {
            integrated_lufs,
            loudness_range_lu,
            true_peak_dbfs,
            is_clipped: self.is_clipped,
            duration_frames_48k: self.total_frames,
            block_powers: self.block_powers,
        }
    }
}

/// Aggregates ITU-R BS.1770-4 `400 ms` block powers across all movements/tracks of an
/// album or multi-disc opera to compute one coherent `album_integrated_lufs`.
#[derive(Debug, Default, Clone)]
pub struct Bs1770AlbumAggregator {
    all_block_powers: Vec<f64>,
}

impl Bs1770AlbumAggregator {
    pub fn new() -> Self {
        Self {
            all_block_powers: Vec::new(),
        }
    }

    pub fn push_track(&mut self, track: &LoudnessMeasurement) {
        self.all_block_powers.extend_from_slice(&track.block_powers);
    }

    pub fn finish_album_lufs(&self) -> Option<f32> {
        compute_gated_lufs(&self.all_block_powers)
    }
}

/// Convenience helper measuring a full interleaved `48 kHz` stereo buffer in one call.
pub fn analyze_track_bs1770(interleaved_48k_stereo: &[f32]) -> LoudnessMeasurement {
    let mut meter = Bs1770Meter::new();
    meter.push_interleaved_48k_stereo(interleaved_48k_stereo);
    meter.finish()
}

#[inline]
fn power_to_lufs(power: f64) -> f64 {
    -0.691 + 10.0 * power.log10()
}

/// Two-stage ITU-R BS.1770-4 gating (`-70 LUFS` absolute gate followed by `-10 LU` relative gate).
pub fn compute_gated_lufs(block_powers: &[f64]) -> Option<f32> {
    if block_powers.is_empty() {
        return None;
    }

    // Stage 1: Absolute gate at -70.0 LUFS
    let mut abs_sum = 0.0_f64;
    let mut abs_count = 0_usize;
    for &p in block_powers {
        if p > 0.0 && power_to_lufs(p) > ABSOLUTE_GATE_LUFS {
            abs_sum += p;
            abs_count += 1;
        }
    }
    if abs_count == 0 {
        return None;
    }

    let relative_gate_lufs = power_to_lufs(abs_sum / (abs_count as f64)) - 10.0;

    // Stage 2: Relative gate at (Gamma_abs_mean - 10.0 LU)
    let mut rel_sum = 0.0_f64;
    let mut rel_count = 0_usize;
    for &p in block_powers {
        if p > 0.0 && power_to_lufs(p) > relative_gate_lufs {
            rel_sum += p;
            rel_count += 1;
        }
    }
    if rel_count == 0 {
        return None;
    }

    let lufs = power_to_lufs(rel_sum / (rel_count as f64)) as f32;
    if lufs.is_finite() { Some(lufs) } else { None }
}

/// Computes 10th-to-95th percentile gated loudness range (`LRA` in `LU`, EBU Tech 3342).
fn compute_loudness_range_lu(block_powers: &[f64]) -> Option<f32> {
    if block_powers.len() < 4 {
        return None;
    }
    let mut abs_valid: Vec<f64> = block_powers
        .iter()
        .copied()
        .filter(|&p| p > 0.0 && power_to_lufs(p) > ABSOLUTE_GATE_LUFS)
        .collect();
    if abs_valid.len() < 4 {
        return None;
    }
    let abs_mean = abs_valid.iter().sum::<f64>() / (abs_valid.len() as f64);
    let rel_gate = power_to_lufs(abs_mean) - 20.0; // EBU Tech 3342 uses -20 LU relative gate for LRA
    abs_valid.retain(|&p| power_to_lufs(p) >= rel_gate);
    if abs_valid.len() < 4 {
        return None;
    }
    let mut lufs_vals: Vec<f64> = abs_valid.into_iter().map(power_to_lufs).collect();
    lufs_vals.sort_by(|a, b| a.total_cmp(b));

    let p10 = lufs_vals[(lufs_vals.len() - 1) * 10 / 100];
    let p95 = lufs_vals[(lufs_vals.len() - 1) * 95 / 100];
    Some((p95 - p10).max(0.0) as f32)
}

#[inline]
fn cubic_interp(frac: f32, ym1: f32, y0: f32, y1: f32, y2: f32) -> f32 {
    let c0 = y0;
    let c1 = 0.5 * (y1 - ym1);
    let c2 = ym1 - 2.5 * y0 + 2.0 * y1 - 0.5 * y2;
    let c3 = 0.5 * (y2 - ym1) + 1.5 * (y0 - y1);
    ((c3 * frac + c2) * frac + c1) * frac + c0
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::f32::consts::PI;

    fn generate_stereo_sine_48k(freq_hz: f32, amplitude: f32, seconds: usize) -> Vec<f32> {
        let frames = 48_000 * seconds;
        let mut out = Vec::with_capacity(frames * 2);
        for n in 0..frames {
            let s = (2.0 * PI * freq_hz * (n as f32) / 48_000.0).sin() * amplitude;
            out.push(s);
            out.push(s);
        }
        out
    }

    #[test]
    fn measures_1khz_reference_sine_within_itu_bs1770_tolerance() {
        // -23.0 dBFS peak stereo 997 Hz sine wave:
        // Peak amplitude = 10^(-23/20) = 0.07079458.
        // Mean square per channel = A^2 / 2; stereo sum (z_L + z_R) = A^2 = 10^(-23/10).
        // At ~1 kHz, K-weighting gain is ~+0.69 dB, so ITU-R BS.1770-4 specifies a 0 dBFS
        // 997 Hz stereo sine wave reads -3.01 + 2.32 ~= -0.69..0.0 LUFS depending on stereo sum;
        // specifically: -0.691 + 10*log10(A^2 * K_1kHz^2) ~= -23.0 LUFS!
        let amp = 10.0_f32.powf(-23.0 / 20.0);
        let pcm = generate_stereo_sine_48k(997.0, amp, 3);
        let m = analyze_track_bs1770(&pcm);
        let lufs = m.integrated_lufs.expect("valid integrated LUFS");
        assert!(
            (lufs - (-23.0)).abs() < 0.20,
            "expected ~-23.0 LUFS for -23 dBFS 997 Hz stereo sine, got {lufs:.3} LUFS"
        );
        assert!(!m.is_clipped);
        assert!((m.true_peak_dbfs - (-23.0)).abs() < 0.15);
    }

    #[test]
    fn album_aggregator_preserves_adagio_to_finale_dynamic_contrast() {
        // Adagio movement at -34 dBFS, Finale movement at -16 dBFS
        let adagio = analyze_track_bs1770(&generate_stereo_sine_48k(
            997.0,
            10.0_f32.powf(-34.0 / 20.0),
            3,
        ));
        let finale = analyze_track_bs1770(&generate_stereo_sine_48k(
            997.0,
            10.0_f32.powf(-16.0 / 20.0),
            3,
        ));

        let mut agg = Bs1770AlbumAggregator::new();
        agg.push_track(&adagio);
        agg.push_track(&finale);
        let album_lufs = agg.finish_album_lufs().expect("valid album LUFS");

        // Album LUFS is dominated by the loud Finale (~-18.9 LUFS across equal durations, and
        // specifically with -10 LU relative gate the -34 LUFS Adagio is gated out just as
        // ITU-R BS.1770-4 intends so the Finale never clips when album gain targets -18 LUFS!).
        assert!(
            album_lufs > -20.0 && album_lufs < -15.0,
            "unexpected album LUFS: {album_lufs}"
        );
    }

    #[test]
    fn detects_intersample_true_peak_above_sample_peak() {
        // 12 kHz cosine shifted by pi/4 produces sample values at cos(pi/4) = 0.7071 (-3 dBFS)
        // while true inter-sample peak reaches 1.0 (0 dBTP)! Scaling by 1.35 puts samples
        // at 0.954 (< 1.0 unclipped samples) while true inter-sample peak exceeds +2.3 dBTP!
        let frames = 4800;
        let mut pcm = Vec::with_capacity(frames * 2);
        for n in 0..frames {
            let s = (PI * 0.5 * (n as f32) + PI * 0.25).cos() * 1.35;
            pcm.push(s);
            pcm.push(s);
        }
        let m = analyze_track_bs1770(&pcm);
        assert!(
            m.true_peak_dbfs > 1.5,
            "expected inter-sample true peak > +1.5 dBTP, got {:.2} dBTP",
            m.true_peak_dbfs
        );
    }
}
