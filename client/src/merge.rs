//! Combines a roll call edited here with a newer one from the server, name by name.
//! Same rules as the web app's `src/lib/roll-call-merge.ts`.

use std::collections::HashSet;

use crate::dto::RollCallData;

/// Keeps what either side added to `base` and drops what either side removed. Without a `base`
/// nothing counts as removed.
pub(crate) fn merge_roll_calls(
    base: Option<&RollCallData>,
    remote: &RollCallData,
    local: &RollCallData,
) -> RollCallData {
    let base_original = base.map_or(&[][..], |base| &base.original);
    let base_additional = base.map_or(&[][..], |base| &base.additional);
    let base_present = base.map_or(&[][..], |base| &base.present);
    let original = merge_names(base_original, &local.original, &remote.original);
    let additional = merge_names(base_additional, &local.additional, &remote.additional);
    let present = keys(&merge_names(base_present, &local.present, &remote.present));
    RollCallData {
        present: original
            .iter()
            .chain(&additional)
            .filter(|name| present.contains(&key(name)))
            .cloned()
            .collect(),
        original,
        additional,
    }
}

fn merge_names(base: &[String], local: &[String], remote: &[String]) -> Vec<String> {
    let (in_base, in_local, in_remote) = (keys(base), keys(local), keys(remote));
    let mut taken = HashSet::new();
    remote
        .iter()
        .chain(local)
        .filter(|name| {
            let id = key(name);
            let is_kept =
                !in_base.contains(&id) || (in_local.contains(&id) && in_remote.contains(&id));
            !id.is_empty() && taken.insert(id) && is_kept
        })
        .cloned()
        .collect()
}

fn keys(names: &[String]) -> HashSet<String> {
    names.iter().map(|name| key(name)).collect()
}

fn key(name: &str) -> String {
    name.trim().to_lowercase()
}

#[cfg(test)]
mod tests {
    use super::*;

    fn roll_call(original: &[&str], present: &[&str], additional: &[&str]) -> RollCallData {
        let owned = |names: &[&str]| names.iter().map(|name| (*name).to_owned()).collect();
        RollCallData {
            original: owned(original),
            present: owned(present),
            additional: owned(additional),
        }
    }

    #[test]
    fn both_sides_keep_their_own_changes() {
        let base = roll_call(&["Alex", "Blair"], &["Alex", "Blair"], &[]);
        let local = roll_call(&["Alex", "Blair"], &["Blair"], &[]);
        let remote = roll_call(&["Alex", "Blair"], &["Alex", "Blair", "Casey"], &["Casey"]);
        assert_eq!(
            merge_roll_calls(Some(&base), &remote, &local),
            roll_call(&["Alex", "Blair"], &["Blair", "Casey"], &["Casey"])
        );
    }

    #[test]
    fn without_a_base_nobody_is_dropped() {
        let local = roll_call(&["Alex"], &["Alex"], &[" casey "]);
        let remote = roll_call(&["Alex", "Blair"], &["Blair"], &["Casey"]);
        assert_eq!(
            merge_roll_calls(None, &remote, &local),
            roll_call(&["Alex", "Blair"], &["Alex", "Blair"], &["Casey"])
        );
    }
}
