// SPDX-License-Identifier: GPL-3.0-only

//! The control plane validates `dsp_preset` against a fixed list before it
//! writes a snapshot. This test keeps that list and the engine enum in step:
//! both sides compare against `control/internal/state/testdata/dsp_presets.json`.

use shostakovich_dsp::DspPreset;

/// Every variant, kept exhaustive by the match below: adding a variant to
/// `DspPreset` fails to compile here until it is listed (and the fixture updated).
fn all_presets() -> Vec<DspPreset> {
    let all = vec![
        DspPreset::Classical,
        DspPreset::GeneralRadio,
        DspPreset::TalkPodcast,
        DspPreset::Custom,
    ];
    for p in &all {
        match p {
            DspPreset::Classical
            | DspPreset::GeneralRadio
            | DspPreset::TalkPodcast
            | DspPreset::Custom => {}
        }
    }
    all
}

#[test]
fn preset_names_match_control_plane_fixture() {
    let fixture_path = concat!(
        env!("CARGO_MANIFEST_DIR"),
        "/../../../control/internal/state/testdata/dsp_presets.json"
    );
    let fixture: Vec<String> = serde_json::from_str(
        &std::fs::read_to_string(fixture_path).expect("read dsp_presets.json fixture"),
    )
    .expect("parse fixture");

    let engine: Vec<String> = all_presets()
        .iter()
        .map(|p| {
            serde_json::to_value(p)
                .unwrap()
                .as_str()
                .unwrap()
                .to_owned()
        })
        .collect();
    assert_eq!(engine, fixture);

    for name in &fixture {
        let parsed: DspPreset =
            serde_json::from_value(serde_json::Value::String(name.clone())).unwrap();
        assert!(all_presets().contains(&parsed));
    }
}
