// SPDX-License-Identifier: GPL-3.0-only

//! Waveform peak/RMS envelope extraction and automatic silence-threshold cue suggestion
//! (`shostakovich-engine --waveform <file>`) for the Visual Cue Editor.

use serde::{Deserialize, Serialize};
use shostakovich_codecs::decoder::decode_file_to_48k_stereo;
use shostakovich_dsp::{ENGINE_CHANNELS, ENGINE_SAMPLE_RATE_HZ};
use std::path::Path;

/// Compact waveform summary for visual cue-in / cue-out / crossfade editing in the Web UI.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct WaveformEnvelopeReport {
    pub duration_frames_48k: u64,
    pub duration_seconds: f64,
    pub buckets: usize,
    pub peaks: Vec<f32>,
    pub rms: Vec<f32>,
    pub suggested_cue_in_frames_48k: u64,
    pub suggested_cue_out_frames_48k: u64,
}

/// Decodes `audio_path` to `48 kHz` stereo and computes a `num_buckets`-column peak & RMS
/// waveform envelope plus `-54 dBFS` leading/trailing silence trim suggestions.
pub fn compute_file_waveform(
    audio_path: &Path,
    num_buckets: usize,
) -> Result<WaveformEnvelopeReport, String> {
    let decoded = decode_file_to_48k_stereo(audio_path).map_err(|e| e.to_string())?;
    let total_frames = decoded.samples_48k_stereo.len() / ENGINE_CHANNELS;
    let buckets = num_buckets.clamp(16, 2048);

    if total_frames == 0 {
        return Ok(WaveformEnvelopeReport {
            duration_frames_48k: 0,
            duration_seconds: 0.0,
            buckets,
            peaks: vec![0.0; buckets],
            rms: vec![0.0; buckets],
            suggested_cue_in_frames_48k: 0,
            suggested_cue_out_frames_48k: 0,
        });
    }

    let mut peaks = Vec::with_capacity(buckets);
    let mut rms = Vec::with_capacity(buckets);

    for b in 0..buckets {
        let start_f = (b * total_frames) / buckets;
        let end_f = (((b + 1) * total_frames) / buckets)
            .max(start_f + 1)
            .min(total_frames);
        let slice = &decoded.samples_48k_stereo[start_f * 2..end_f * 2];

        let mut max_p = 0.0_f32;
        let mut sum_sq = 0.0_f64;
        for &s in slice {
            let a = if s.is_finite() { s.abs() } else { 0.0 };
            if a > max_p {
                max_p = a;
            }
            sum_sq += f64::from(a) * f64::from(a);
        }
        peaks.push(max_p.min(1.0));
        let bucket_rms = ((sum_sq / (slice.len().max(1) as f64)).sqrt() as f32).min(1.0);
        rms.push(bucket_rms);
    }

    // Detect leading & trailing digital silence below -54 dBFS (~0.0020 linear)
    let silence_thresh = 0.0020_f32;
    let mut cue_in = 0_usize;
    for (idx, frame) in decoded
        .samples_48k_stereo
        .as_chunks::<2>()
        .0
        .iter()
        .enumerate()
    {
        if frame[0].abs().max(frame[1].abs()) >= silence_thresh {
            cue_in = idx;
            break;
        }
    }
    let mut cue_out = total_frames;
    for (rev_idx, frame) in decoded
        .samples_48k_stereo
        .as_chunks::<2>()
        .0
        .iter()
        .rev()
        .enumerate()
    {
        if frame[0].abs().max(frame[1].abs()) >= silence_thresh {
            cue_out = total_frames - rev_idx;
            break;
        }
    }
    if cue_out <= cue_in {
        cue_in = 0;
        cue_out = total_frames;
    }

    Ok(WaveformEnvelopeReport {
        duration_frames_48k: total_frames as u64,
        duration_seconds: (total_frames as f64) / f64::from(ENGINE_SAMPLE_RATE_HZ),
        buckets,
        peaks,
        rms,
        suggested_cue_in_frames_48k: cue_in as u64,
        suggested_cue_out_frames_48k: cue_out as u64,
    })
}
