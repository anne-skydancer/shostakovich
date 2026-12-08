// SPDX-License-Identifier: GPL-3.0-only

//! Offline ITU-R BS.1770-4 library loudness, true-peak, DRM, and digital-clipping
//! analyzer invoked via `shostakovich-engine --analyze-library <dir>`.

use serde::{Deserialize, Serialize};
use shostakovich_codecs::decoder::{DecodeError, decode_file_to_48k_stereo};
use shostakovich_dsp::bs1770::{Bs1770AlbumAggregator, analyze_track_bs1770};
use std::collections::BTreeMap;
use std::fs;
use std::path::{Path, PathBuf};

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct AnalyzedTrackReport {
    pub relative_path: String,
    pub integrated_lufs: Option<f32>,
    pub loudness_range_lu: Option<f32>,
    pub true_peak_dbfs: f32,
    pub duration_frames_48k: u64,
    pub is_clipped: bool,
    pub is_encrypted: bool,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct AnalyzedAlbumReport {
    pub relative_dir: String,
    pub album_integrated_lufs: Option<f32>,
    pub tracks: Vec<AnalyzedTrackReport>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct LibraryLoudnessReport {
    pub albums: Vec<AnalyzedAlbumReport>,
}

/// Recursively walks `root_dir`, measuring ITU-R BS.1770-4 track loudness, 4x inter-sample
/// True Peak, digital clipping runs, DRM encryption status, and multi-movement album loudness.
pub fn analyze_library_directory(root_dir: &Path) -> Result<LibraryLoudnessReport, String> {
    let mut files = Vec::new();
    collect_audio_files(root_dir, &mut files)?;
    files.sort();

    let mut grouped: BTreeMap<String, Vec<PathBuf>> = BTreeMap::new();
    for path in files {
        let Ok(rel) = path.strip_prefix(root_dir) else {
            continue;
        };
        let rel_slash = rel.to_string_lossy().replace('\\', "/");
        let rel_dir = match rel_slash.rsplit_once('/') {
            Some((dir, _)) => dir.to_string(),
            None => String::from("."),
        };
        grouped.entry(rel_dir).or_default().push(path);
    }

    let mut albums = Vec::with_capacity(grouped.len());
    for (rel_dir, track_paths) in grouped {
        let mut agg = Bs1770AlbumAggregator::new();
        let mut tracks = Vec::with_capacity(track_paths.len());

        for p in track_paths {
            let rel_slash = p
                .strip_prefix(root_dir)
                .unwrap_or(&p)
                .to_string_lossy()
                .replace('\\', "/");

            match decode_file_to_48k_stereo(&p) {
                Ok(decoded) => {
                    let m = analyze_track_bs1770(&decoded.samples_48k_stereo);
                    agg.push_track(&m);
                    tracks.push(AnalyzedTrackReport {
                        relative_path: rel_slash,
                        integrated_lufs: m.integrated_lufs,
                        loudness_range_lu: m.loudness_range_lu,
                        true_peak_dbfs: m.true_peak_dbfs,
                        duration_frames_48k: m.duration_frames_48k,
                        is_clipped: m.is_clipped || decoded.is_clipped,
                        is_encrypted: false,
                    });
                }
                Err(DecodeError::Encrypted(_)) => {
                    tracks.push(AnalyzedTrackReport {
                        relative_path: rel_slash,
                        integrated_lufs: None,
                        loudness_range_lu: None,
                        true_peak_dbfs: -120.0,
                        duration_frames_48k: 0,
                        is_clipped: false,
                        is_encrypted: true,
                    });
                }
                Err(_) => continue,
            }
        }

        albums.push(AnalyzedAlbumReport {
            relative_dir: rel_dir,
            album_integrated_lufs: agg.finish_album_lufs(),
            tracks,
        });
    }

    Ok(LibraryLoudnessReport { albums })
}

fn collect_audio_files(dir: &Path, out: &mut Vec<PathBuf>) -> Result<(), String> {
    if !dir.exists() {
        return Ok(());
    }
    let entries = fs::read_dir(dir).map_err(|e| format!("readdir {}: {e}", dir.display()))?;
    for ent in entries.flatten() {
        let path = ent.path();
        if path.is_dir() {
            collect_audio_files(&path, out)?;
        } else if let Some(ext) = path.extension().and_then(|s| s.to_str()) {
            let lower = ext.to_ascii_lowercase();
            if matches!(
                lower.as_str(),
                "flac" | "wav" | "aiff" | "aif" | "mp3" | "ogg" | "opus" | "m4a" | "aac" | "m4p"
            ) {
                out.push(path);
            }
        }
    }
    Ok(())
}
