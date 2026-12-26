use done_when_core::merge_note;
use serde::Deserialize;

#[derive(Deserialize)]
struct Fixture {
    cases: Vec<Case>,
}

#[derive(Deserialize)]
struct Case {
    name: String,
    base: String,
    local: String,
    remote: String,
    expected: String,
}

#[test]
fn note_merge_matches_the_shared_cases() {
    let raw = include_str!("../../fixtures/meeting-hud/note-merge/cases.json");
    let fixture: Fixture = serde_json::from_str(raw).expect("parse shared cases");
    for case in fixture.cases {
        assert_eq!(
            merge_note(&case.base, &case.local, &case.remote),
            case.expected,
            "{}",
            case.name
        );
    }
}

#[test]
fn edits_beside_accented_text_and_emoji_keep_whole_characters() {
    // é and è, and 😀 and 😁, share their first bytes, so a byte-wise comparison would split them.
    for (base, local, remote, expected) in [
        ("né café", "nè café", "né cafés", "nè cafés"),
        ("a😀bc", "a😁bc", "a😀bcd", "a😁bcd"),
        ("a😀", "a😁", "a😂", "a😂 [or: a😁]"),
        ("Go été", "Go  été", "Go étés", "Go  étés"),
    ] {
        assert_eq!(merge_note(base, local, remote), expected, "{base}");
    }
}
