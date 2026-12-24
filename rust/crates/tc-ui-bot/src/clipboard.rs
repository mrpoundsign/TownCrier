//! Sub-action clipboard payload serialization (`towncrier.subactions.v1`) and
//! recursive sub-action tree mutation helpers (insert, remove, duplicate, reorder).

use std::collections::{BTreeMap, BTreeSet};

use serde::{Deserialize, Serialize};
use tc_config::{
    clone_csharp_script, clone_sub_actions, BotAutomationConfig, BotCSharpScriptDef,
    BotSubActionDef,
};
use uuid::Uuid;

/// Format tag matching Go `internal/ui/bot_subaction_clipboard.go`.
pub const SUB_ACTION_CLIPBOARD_FORMAT: &str = "towncrier.subactions.v1";

/// Serializable clipboard payload for Cut/Copy/Paste of sub-actions.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct SubActionClipboardPayload {
    pub format: String,
    pub version: u32,
    pub steps: Vec<BotSubActionDef>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub csharp_scripts: Vec<BotCSharpScriptDef>,
}

/// Identifies a branch list inside a recursive sub-action tree.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub enum BranchSlot {
    Then,
    Else,
    Body,
}

/// Addresses a specific step anywhere inside a recursive sub-action tree.
/// Each pair `(index, slot)` descends into `steps[index].<slot>` until the final step index.
#[derive(Debug, Clone, PartialEq, Eq, Hash)]
pub struct SubActionPath {
    pub ancestors: Vec<(usize, BranchSlot)>,
    pub index: usize,
}

impl SubActionPath {
    pub fn root(index: usize) -> Self {
        Self {
            ancestors: Vec::new(),
            index,
        }
    }

    pub fn child(&self, slot: BranchSlot, index: usize) -> Self {
        let mut ancestors = self.ancestors.clone();
        ancestors.push((self.index, slot));
        Self { ancestors, index }
    }

    pub fn parent_list_path(&self) -> Vec<(usize, BranchSlot)> {
        self.ancestors.clone()
    }

    pub fn branch_list_path(&self, slot: BranchSlot) -> Vec<(usize, BranchSlot)> {
        let mut p = self.ancestors.clone();
        p.push((self.index, slot));
        p
    }

    pub fn stable_key(&self) -> String {
        let mut s = String::new();
        for (idx, slot) in &self.ancestors {
            let tag = match slot {
                BranchSlot::Then => "t",
                BranchSlot::Else => "e",
                BranchSlot::Body => "b",
            };
            s.push_str(&format!("{idx}{tag}."));
        }
        s.push_str(&self.index.to_string());
        s
    }
}

/// Generates a unique ID with a readable prefix.
pub fn new_bot_item_id(prefix: &str) -> String {
    let short = Uuid::new_v4().simple().to_string();
    format!("{prefix}-{}", &short[..12])
}

/// Builds a clipboard payload for the given `steps`, bundling any referenced C# scripts.
pub fn build_clipboard_payload(
    cfg: &BotAutomationConfig,
    steps: &[BotSubActionDef],
) -> SubActionClipboardPayload {
    let cloned_steps = clone_sub_actions(steps);
    let scripts_by_id: BTreeMap<&str, &BotCSharpScriptDef> = cfg
        .csharp_scripts
        .iter()
        .filter(|s| !s.id.trim().is_empty())
        .map(|s| (s.id.trim(), s))
        .collect();

    let mut bundled = Vec::new();
    let mut seen = BTreeSet::new();
    collect_bundled_scripts(&cloned_steps, &scripts_by_id, &mut seen, &mut bundled);

    SubActionClipboardPayload {
        format: SUB_ACTION_CLIPBOARD_FORMAT.to_string(),
        version: 1,
        steps: cloned_steps,
        csharp_scripts: bundled,
    }
}

fn collect_bundled_scripts(
    steps: &[BotSubActionDef],
    scripts_by_id: &BTreeMap<&str, &BotCSharpScriptDef>,
    seen: &mut BTreeSet<String>,
    out: &mut Vec<BotCSharpScriptDef>,
) {
    for sa in steps {
        if sa.kind.trim().eq_ignore_ascii_case("plugin_action") {
            if let Some(sid) = sa.params.get("script_id").map(|s| s.trim()) {
                if !sid.is_empty() && seen.insert(sid.to_string()) {
                    if let Some(sc) = scripts_by_id.get(sid) {
                        out.push(clone_csharp_script(sc));
                    }
                }
            }
        }
        collect_bundled_scripts(&sa.then_sub_actions, scripts_by_id, seen, out);
        collect_bundled_scripts(&sa.else_sub_actions, scripts_by_id, seen, out);
        collect_bundled_scripts(&sa.sub_actions, scripts_by_id, seen, out);
    }
}

/// Serializes a clipboard payload to JSON.
pub fn encode_clipboard_payload(payload: &SubActionClipboardPayload) -> Result<String, String> {
    serde_json::to_string(payload).map_err(|e| format!("encode clipboard: {e}"))
}

/// Parses a JSON clipboard payload, returning `None` if format/version do not match.
pub fn decode_clipboard_payload(raw: &str) -> Option<SubActionClipboardPayload> {
    let trimmed = raw.trim();
    if !trimmed.starts_with('{') {
        return None;
    }
    let payload: SubActionClipboardPayload = serde_json::from_str(trimmed).ok()?;
    if payload.format != SUB_ACTION_CLIPBOARD_FORMAT
        || payload.version != 1
        || payload.steps.is_empty()
    {
        return None;
    }
    Some(payload)
}

/// Clones clipboard steps with fresh unique IDs recursively (and remaps bundled C# scripts).
pub fn prepare_cloned_sub_actions_for_insert(
    cfg: &mut BotAutomationConfig,
    action_id: &str,
    action_name: &str,
    payload: &SubActionClipboardPayload,
) -> Vec<BotSubActionDef> {
    let mut prepared = clone_sub_actions(&payload.steps);
    let bundled_by_id: BTreeMap<String, BotCSharpScriptDef> = payload
        .csharp_scripts
        .iter()
        .filter(|s| !s.id.trim().is_empty())
        .map(|s| (s.id.trim().to_string(), clone_csharp_script(s)))
        .collect();
    assign_fresh_ids_recursive(&mut prepared, cfg, &bundled_by_id, action_id, action_name);
    prepared
}

fn assign_fresh_ids_recursive(
    steps: &mut [BotSubActionDef],
    cfg: &mut BotAutomationConfig,
    bundled_by_id: &BTreeMap<String, BotCSharpScriptDef>,
    action_id: &str,
    action_name: &str,
) {
    for sa in steps {
        sa.id = new_bot_item_id("step");
        if sa.kind.trim().eq_ignore_ascii_case("plugin_action")
            && sa.plugin_action_id.trim() == "run_csharp_script"
        {
            if let Some(orig_id) = sa.params.get("script_id").cloned() {
                if let Some(src) = bundled_by_id.get(orig_id.trim()) {
                    let mut cloned = clone_csharp_script(src);
                    let new_id = new_bot_item_id("cs");
                    cloned.id = new_id.clone();
                    cloned.action_id = action_id.to_string();
                    cloned.action_name = action_name.to_string();
                    cfg.csharp_scripts.push(cloned);
                    sa.params.insert("script_id".to_string(), new_id);
                }
            }
        }
        assign_fresh_ids_recursive(
            &mut sa.then_sub_actions,
            cfg,
            bundled_by_id,
            action_id,
            action_name,
        );
        assign_fresh_ids_recursive(
            &mut sa.else_sub_actions,
            cfg,
            bundled_by_id,
            action_id,
            action_name,
        );
        assign_fresh_ids_recursive(
            &mut sa.sub_actions,
            cfg,
            bundled_by_id,
            action_id,
            action_name,
        );
    }
}

/// Counts all sub-actions including nested branch children.
pub fn count_steps_recursive(steps: &[BotSubActionDef]) -> usize {
    steps
        .iter()
        .map(|s| {
            1 + count_steps_recursive(&s.then_sub_actions)
                + count_steps_recursive(&s.else_sub_actions)
                + count_steps_recursive(&s.sub_actions)
        })
        .sum()
}

/// Resolves a mutable reference to the target branch `Vec<BotSubActionDef>`.
pub fn resolve_list_mut<'a>(
    root: &'a mut Vec<BotSubActionDef>,
    list_path: &[(usize, BranchSlot)],
) -> Option<&'a mut Vec<BotSubActionDef>> {
    let mut cur = root;
    for &(idx, slot) in list_path {
        let step = cur.get_mut(idx)?;
        cur = match slot {
            BranchSlot::Then => &mut step.then_sub_actions,
            BranchSlot::Else => &mut step.else_sub_actions,
            BranchSlot::Body => &mut step.sub_actions,
        };
    }
    Some(cur)
}

/// Removes and returns the step at `path`.
pub fn remove_step(
    root: &mut Vec<BotSubActionDef>,
    path: &SubActionPath,
) -> Option<BotSubActionDef> {
    let list = resolve_list_mut(root, &path.ancestors)?;
    if path.index >= list.len() {
        return None;
    }
    Some(list.remove(path.index))
}

/// Inserts `steps` at `index` (clamped to list length) inside `list_path`.
pub fn insert_steps_at(
    root: &mut Vec<BotSubActionDef>,
    list_path: &[(usize, BranchSlot)],
    index: usize,
    steps: Vec<BotSubActionDef>,
) -> bool {
    let Some(list) = resolve_list_mut(root, list_path) else {
        return false;
    };
    let pos = index.min(list.len());
    for (offset, step) in steps.into_iter().enumerate() {
        list.insert(pos + offset, step);
    }
    true
}

/// Moves the step at `path` one slot earlier in its parent list.
pub fn move_step_up(
    root: &mut Vec<BotSubActionDef>,
    path: &SubActionPath,
) -> Option<SubActionPath> {
    if path.index == 0 {
        return None;
    }
    let list = resolve_list_mut(root, &path.ancestors)?;
    if path.index >= list.len() {
        return None;
    }
    list.swap(path.index, path.index - 1);
    Some(SubActionPath {
        ancestors: path.ancestors.clone(),
        index: path.index - 1,
    })
}

/// Moves the step at `path` one slot later in its parent list.
pub fn move_step_down(
    root: &mut Vec<BotSubActionDef>,
    path: &SubActionPath,
) -> Option<SubActionPath> {
    let list = resolve_list_mut(root, &path.ancestors)?;
    if path.index + 1 >= list.len() {
        return None;
    }
    list.swap(path.index, path.index + 1);
    Some(SubActionPath {
        ancestors: path.ancestors.clone(),
        index: path.index + 1,
    })
}

/// Duplicates the step at `path` directly after itself with fresh IDs.
pub fn duplicate_step(
    root: &mut Vec<BotSubActionDef>,
    path: &SubActionPath,
    cfg: &mut BotAutomationConfig,
    action_id: &str,
    action_name: &str,
) -> Option<SubActionPath> {
    let cloned = {
        let list = resolve_list_mut(root, &path.ancestors)?;
        list.get(path.index)?.clone()
    };
    let payload = build_clipboard_payload(cfg, &[cloned]);
    let prepared = prepare_cloned_sub_actions_for_insert(cfg, action_id, action_name, &payload);
    if insert_steps_at(root, &path.ancestors, path.index + 1, prepared) {
        Some(SubActionPath {
            ancestors: path.ancestors.clone(),
            index: path.index + 1,
        })
    } else {
        None
    }
}
