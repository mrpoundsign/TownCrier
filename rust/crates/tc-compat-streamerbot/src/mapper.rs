//! Translates decoded Streamer.bot export packages into native TownCrier bot definitions
//! paired with a compatibility report and collision-free selection applier.
//!
//! Ported from Go `internal/compat/streamerbot/mapper.go`.

use std::collections::{BTreeMap, HashMap, HashSet};

use serde::{Deserialize, Serialize};
use serde_json::{json, Map, Value};
use tc_config::{
    normalize_bot_automation_config, normalize_comment_color, BotActionDef, BotAutomationConfig,
    BotCSharpScriptDef, BotCommandDef, BotDeckVisualDef, BotOBSTransform, BotQueueDef,
    BotSubActionDef, BotTimerDef, BotTriggerDef,
};

use crate::decode::{
    decode_base64_flexible, raw_bool, raw_float, raw_int, raw_string, raw_string_map,
    raw_string_slice, strip_whitespace, ExportMeta, ExportPackage, SBAction, SBCommand,
    SBSubAction, SBTimer, SBTrigger,
};

const SB_NIL_GUID: &str = "00000000-0000-0000-0000-000000000000";

/// Describes how cleanly a Streamer.bot entity maps into TownCrier.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum SupportStatus {
    #[default]
    Supported,
    Partial,
    Unsupported,
    #[serde(rename = "csharp")]
    CSharp,
}

/// Configures Streamer.bot-to-TownCrier mapping behavior.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct MapOptions {
    /// Optionally binds Execute C# Code sub-actions to an installed C# sidecar plugin.
    pub csharp_plugin_uuid: String,
}

/// Describes an Execute C# Code block detected in a Streamer.bot export.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct ImportedCSharpScript {
    pub id: String,
    pub action_id: String,
    pub action_name: String,
    pub sub_action_name: String,
    pub code: String,
    #[serde(skip_serializing_if = "Vec::is_empty", default)]
    pub references: Vec<String>,
    pub line_count: usize,
}

/// Compatibility details for a single Streamer.bot sub-action.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct SubActionReport {
    pub index: usize,
    pub source_name: String,
    pub source_type: String,
    #[serde(skip_serializing_if = "String::is_empty", default)]
    pub target_kind: String,
    pub status: SupportStatus,
    #[serde(skip_serializing_if = "String::is_empty", default)]
    pub note: String,
    #[serde(skip_serializing_if = "Option::is_none", default)]
    pub csharp: Option<ImportedCSharpScript>,
    #[serde(skip_serializing_if = "is_zero_usize", default)]
    pub unsupported_children: usize,
}

/// Compatibility details for a single Streamer.bot trigger or timer.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct TriggerReport {
    pub source_name: String,
    pub source_type: String,
    #[serde(skip_serializing_if = "String::is_empty", default)]
    pub target_summary: String,
    pub status: SupportStatus,
    #[serde(skip_serializing_if = "String::is_empty", default)]
    pub note: String,
}

/// Pairs a mapped TownCrier action and its linked commands/triggers/timers with preview diagnostics.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct MappedActionItem {
    pub source_id: String,
    pub name: String,
    #[serde(skip_serializing_if = "String::is_empty", default)]
    pub group: String,
    pub action: BotActionDef,
    #[serde(skip_serializing_if = "Vec::is_empty", default)]
    pub commands: Vec<BotCommandDef>,
    #[serde(skip_serializing_if = "Vec::is_empty", default)]
    pub triggers: Vec<BotTriggerDef>,
    #[serde(skip_serializing_if = "Vec::is_empty", default)]
    pub timers: Vec<BotTimerDef>,
    pub status: SupportStatus,
    #[serde(skip_serializing_if = "is_false", default)]
    pub has_csharp: bool,
    #[serde(skip_serializing_if = "Vec::is_empty", default)]
    pub sub_action_reports: Vec<SubActionReport>,
    #[serde(skip_serializing_if = "Vec::is_empty", default)]
    pub trigger_reports: Vec<TriggerReport>,
    #[serde(skip_serializing_if = "Vec::is_empty", default)]
    pub csharp_scripts: Vec<ImportedCSharpScript>,
    #[serde(skip_serializing_if = "Vec::is_empty", default)]
    pub notes: Vec<String>,
}

/// Compatibility counts across an entire export package.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct ImportSummary {
    pub total_actions: usize,
    pub supported_actions: usize,
    pub partial_actions: usize,
    pub unsupported_actions: usize,
    pub unsupported_steps: usize,
    pub csharp_actions: usize,
    pub total_commands: usize,
    pub total_triggers: usize,
    pub total_timers: usize,
    pub total_csharp_scripts: usize,
}

/// Complete preview & import output for a decoded Streamer.bot package.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct MappingResult {
    pub meta: ExportMeta,
    pub actions: Vec<MappedActionItem>,
    #[serde(skip_serializing_if = "Vec::is_empty", default)]
    pub standalone_commands: Vec<BotCommandDef>,
    #[serde(skip_serializing_if = "Vec::is_empty", default)]
    pub standalone_timers: Vec<BotTimerDef>,
    #[serde(skip_serializing_if = "Vec::is_empty", default)]
    pub queues: Vec<BotQueueDef>,
    pub summary: ImportSummary,
}

/// Controls which items from `MappingResult` are committed into TownCrier's `BotAutomationConfig`.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct ImportSelection {
    /// When `None`, all actions are selected (matching Go's `nil` map behavior).
    pub selected_action_indices: Option<HashSet<usize>>,
    pub include_standalone_commands: bool,
    pub include_standalone_timers: bool,
    pub enable_imported_commands: bool,
    pub enable_bot_engine: bool,
}

/// Reports counts and IDs of items added to TownCrier's `BotAutomationConfig`.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct ApplySummary {
    pub actions_added: usize,
    pub commands_added: usize,
    pub triggers_added: usize,
    pub timers_added: usize,
    pub queues_added: usize,
    pub scripts_added: usize,
    pub csharp_skipped: usize,
    pub imported_action_ids: Vec<String>,
}

fn is_zero_usize(v: &usize) -> bool {
    *v == 0
}

fn is_false(b: &bool) -> bool {
    !*b
}

fn sb_template_alias(lower: &str) -> Option<&'static str> {
    Some(match lower {
        "username" => "user",
        "rawinput" => "rawInput",
        "userid" => "userId",
        "targetusername" => "targetUser",
        "targetuserid" => "targetUserId",
        "targetuserdisplayname" => "targetUser",
        "broadcastuser" => "broadcaster",
        "broadcastusername" => "broadcaster",
        "broadcastuserid" => "broadcasterId",
        "msgid" => "messageId",
        "bits" => "amount",
        "tipamount" => "amount",
        "viewers" => "count",
        "rewardname" => "reward",
        "rewardprompt" => "message",
        "cheermessage" => "message",
        "game" => "category",
        "gamename" => "category",
        "cumulative" => "months",
        "monthssubscribed" => "months",
        "currentscene" => "obs.scene",
        "previousscene" => "obs.previousScene",
        _ => return None,
    })
}

/// Rewrites common Streamer.bot `%variable%` tokens into TownCrier's template token names
/// in a single pass so literal percent signs and already-compatible tokens remain intact.
pub fn normalize_template(input: &str) -> String {
    if input.is_empty() || !input.contains('%') {
        return input.to_string();
    }
    let bytes = input.as_bytes();
    let mut out = String::with_capacity(input.len() + 8);
    let mut i = 0;
    while i < bytes.len() {
        if bytes[i] != b'%' {
            let ch = input[i..].chars().next().expect("valid char boundary");
            out.push(ch);
            i += ch.len_utf8();
            continue;
        }
        let Some(end_rel) = input[i + 1..].find('%') else {
            out.push_str(&input[i..]);
            break;
        };
        let tok = &input[i + 1..i + 1 + end_rel];
        if let Some(mapped) = map_sb_token(tok) {
            out.push('%');
            out.push_str(&mapped);
            out.push('%');
            i = i + 1 + end_rel + 1;
            continue;
        }
        out.push('%');
        i += 1;
    }
    out
}

fn map_sb_token(token: &str) -> Option<String> {
    let clean = token.trim();
    if clean.is_empty() {
        return None;
    }
    let lower = clean.to_ascii_lowercase();
    if let Some(mapped) = sb_template_alias(&lower) {
        return Some(mapped.to_string());
    }
    if let Some(rest) = lower.strip_prefix("input") {
        if !rest.is_empty() {
            if let Ok(n) = rest.parse::<usize>() {
                return Some(format!("arg{n}"));
            }
        }
    }
    None
}

/// Translates a decoded Streamer.bot `ExportPackage` into native TownCrier Bot definitions
/// paired with a compatibility report for the Import Preview UI.
pub fn map_package(pkg: &ExportPackage, opts: &MapOptions) -> MappingResult {
    let mut res = MappingResult {
        meta: pkg.meta.clone(),
        ..Default::default()
    };

    let mut queue_names: HashMap<String, String> = HashMap::with_capacity(pkg.data.queues.len());
    for q in &pkg.data.queues {
        let q_id = q.id.trim();
        let mut q_name = q.name.trim();
        if q_name.is_empty() {
            q_name = q_id;
        }
        if q_name.is_empty() {
            continue;
        }
        if !q_id.is_empty() {
            queue_names.insert(q_id.to_string(), q_name.to_string());
        }
        if !q_id.eq_ignore_ascii_case("default")
            && !q_id.eq_ignore_ascii_case("concurrent")
            && !q_name.eq_ignore_ascii_case("Default")
            && !q_name.eq_ignore_ascii_case("Concurrent")
        {
            res.queues.push(BotQueueDef {
                id: q_id.to_string(),
                name: q_name.to_string(),
                blocking: q.blocking,
                max_pending: 64,
            });
        }
    }

    let mut cmd_by_id: HashMap<String, &SBCommand> =
        HashMap::with_capacity(pkg.data.commands.len());
    for cmd in &pkg.data.commands {
        let id = cmd.id.trim();
        if !id.is_empty() {
            cmd_by_id.insert(id.to_string(), cmd);
        }
    }
    let mut linked_cmd_ids: HashSet<String> = HashSet::new();

    let mut timer_by_id: HashMap<String, &SBTimer> = HashMap::with_capacity(pkg.data.timers.len());
    for tmr in &pkg.data.timers {
        let id = tmr.id.trim();
        if !id.is_empty() {
            timer_by_id.insert(id.to_string(), tmr);
        }
    }
    let mut linked_timer_ids: HashSet<String> = HashSet::new();

    let mut action_index_by_id: HashMap<String, usize> =
        HashMap::with_capacity(pkg.data.actions.len());
    let mut action_index_by_name: HashMap<String, usize> =
        HashMap::with_capacity(pkg.data.actions.len());

    for (i, sb_act) in pkg.data.actions.iter().enumerate() {
        let item = map_single_action(
            i,
            sb_act,
            &queue_names,
            &cmd_by_id,
            &mut linked_cmd_ids,
            &timer_by_id,
            &mut linked_timer_ids,
            opts,
        );
        res.actions.push(item);
        let id = sb_act.id.trim();
        if !id.is_empty() {
            action_index_by_id.insert(id.to_string(), i);
        }
        let nm = sb_act.name.trim();
        if !nm.is_empty() {
            action_index_by_name.insert(nm.to_ascii_lowercase(), i);
        }
    }

    // Attach exported Timers referencing actions in this package; keep unlinked ones as standalone.
    for (ti, tmr) in pkg.data.timers.iter().enumerate() {
        if linked_timer_ids.contains(tmr.id.trim()) {
            continue;
        }
        let mut mapped_timer = map_sb_timer(ti, tmr);
        let mut target_idx: Option<usize> = None;
        let aid = tmr.action_id.trim();
        if !aid.is_empty() {
            target_idx = action_index_by_id.get(aid).copied();
        }
        if target_idx.is_none() {
            let aname = tmr.action_name.trim();
            if !aname.is_empty() {
                target_idx = action_index_by_name
                    .get(&aname.to_ascii_lowercase())
                    .copied();
            }
        }
        if let Some(idx) = target_idx {
            mapped_timer.action_id = res.actions[idx].action.id.clone();
            let t_name = mapped_timer.name.clone();
            let interval = mapped_timer.interval_seconds;
            res.actions[idx].timers.push(mapped_timer);
            res.actions[idx].trigger_reports.push(TriggerReport {
                source_name: t_name,
                source_type: "Core.Timer".to_string(),
                target_summary: format!("Timer every {interval}s"),
                status: SupportStatus::Supported,
                note: String::new(),
            });
        } else {
            res.standalone_timers.push(mapped_timer);
        }
    }

    // Any command not referenced by a trigger inside an action may still carry an actionId in Raw or stay standalone.
    for (ci, cmd) in pkg.data.commands.iter().enumerate() {
        if linked_cmd_ids.contains(cmd.id.trim()) {
            continue;
        }
        let Some(mut mapped_cmd) = map_sb_command(ci, cmd, "") else {
            continue;
        };
        let target_action_id = raw_string(&cmd.raw, &["actionId", "action_id"]);
        if !target_action_id.is_empty() {
            if let Some(&idx) = action_index_by_id.get(&target_action_id) {
                mapped_cmd.action_id = res.actions[idx].action.id.clone();
                let c_name = mapped_cmd.name.clone();
                let trig = mapped_cmd.trigger.clone();
                res.actions[idx].commands.push(mapped_cmd);
                res.actions[idx].trigger_reports.push(TriggerReport {
                    source_name: c_name,
                    source_type: "Command".to_string(),
                    target_summary: format!("Command {trig}"),
                    status: SupportStatus::Supported,
                    note: String::new(),
                });
                continue;
            }
        }
        res.standalone_commands.push(mapped_cmd);
    }

    // Compute summary rollups after timers and commands are attached.
    for item in &mut res.actions {
        finalize_action_status(item);
        res.summary.total_actions += 1;
        match item.status {
            SupportStatus::Supported => res.summary.supported_actions += 1,
            SupportStatus::Partial => res.summary.partial_actions += 1,
            SupportStatus::CSharp => res.summary.csharp_actions += 1,
            SupportStatus::Unsupported => res.summary.unsupported_actions += 1,
        }
        res.summary.total_commands += item.commands.len();
        res.summary.total_triggers += item.triggers.len();
        res.summary.total_timers += item.timers.len();
        res.summary.total_csharp_scripts += item.csharp_scripts.len();
        for tr in &item.trigger_reports {
            if tr.status == SupportStatus::Unsupported {
                res.summary.unsupported_steps += 1;
            }
        }
        for sr in &item.sub_action_reports {
            if sr.status == SupportStatus::Unsupported {
                res.summary.unsupported_steps += 1;
            }
            res.summary.unsupported_steps += sr.unsupported_children;
        }
    }
    res.summary.total_commands += res.standalone_commands.len();
    res.summary.total_timers += res.standalone_timers.len();
    res
}

#[allow(clippy::too_many_arguments)]
fn map_single_action(
    action_idx: usize,
    sb_act: &SBAction,
    queue_names: &HashMap<String, String>,
    cmd_by_id: &HashMap<String, &SBCommand>,
    linked_cmd_ids: &mut HashSet<String>,
    timer_by_id: &HashMap<String, &SBTimer>,
    linked_timer_ids: &mut HashSet<String>,
    opts: &MapOptions,
) -> MappedActionItem {
    let act_id = {
        let trimmed = sb_act.id.trim();
        if trimmed.is_empty() {
            format!("sb-action-{}", action_idx + 1)
        } else {
            trimmed.to_string()
        }
    };
    let act_name = {
        let trimmed = sb_act.name.trim();
        if trimmed.is_empty() {
            format!("Imported Action {}", action_idx + 1)
        } else {
            trimmed.to_string()
        }
    };

    let mut queue_id = "default";
    if sb_act.concurrent {
        queue_id = "concurrent";
    } else if !sb_act.queue_id.trim().is_empty() {
        let q = sb_act.queue_id.trim();
        if let Some(q_name) = queue_names.get(q) {
            if q_name.eq_ignore_ascii_case("Concurrent") {
                queue_id = "concurrent";
            }
        } else if q.eq_ignore_ascii_case("concurrent") {
            queue_id = "concurrent";
        }
    } else if sb_act.queue.trim().eq_ignore_ascii_case("Concurrent") {
        queue_id = "concurrent";
    }

    let group = sb_act.group.trim().to_string();
    let mut item = MappedActionItem {
        source_id: act_id.clone(),
        name: act_name.clone(),
        group: group.clone(),
        action: BotActionDef {
            id: act_id.clone(),
            name: act_name.clone(),
            group,
            enabled: sb_act.is_enabled(),
            queue_id: queue_id.to_string(),
            ..Default::default()
        },
        ..Default::default()
    };

    let mut next_idx = 0usize;
    let (mapped_subs, sub_reps, cs_scripts, sub_notes) = flatten_and_map_sub_actions(
        &sb_act.sub_actions,
        &act_id,
        &act_name,
        "",
        opts,
        &mut next_idx,
    );
    item.action.sub_actions = mapped_subs;
    item.sub_action_reports = sub_reps;
    if !cs_scripts.is_empty() {
        item.has_csharp = true;
        item.csharp_scripts.extend(cs_scripts);
    }
    item.notes.extend(sub_notes);

    for (ti, tr) in sb_act.triggers.iter().enumerate() {
        if tr.kind.has_int && tr.kind.int == 702 {
            let vars = raw_string_map(&tr.raw, &["variables", "args"]);
            let var_count = vars.len();
            if var_count > 0 {
                for (k, v) in vars {
                    let clean_key = k.trim().trim_matches('%').trim();
                    if !clean_key.is_empty() {
                        item.action.test_args.insert(clean_key.to_string(), v);
                    }
                }
            }
            let disp_name = {
                let n = tr.name.trim();
                if n.is_empty() {
                    "Test Trigger".to_string()
                } else {
                    n.to_string()
                }
            };
            item.trigger_reports.push(TriggerReport {
                source_name: disp_name,
                source_type: tr.kind.as_string(),
                target_summary: format!("Test Trigger ({var_count} test args)"),
                status: SupportStatus::Supported,
                note: String::new(),
            });
            continue;
        }
        let res_tr = map_trigger(
            ti,
            &act_id,
            tr,
            cmd_by_id,
            linked_cmd_ids,
            timer_by_id,
            linked_timer_ids,
        );
        if !res_tr.report.note.is_empty() && res_tr.report.status != SupportStatus::Supported {
            item.notes.push(res_tr.report.note.clone());
        }
        item.trigger_reports.push(res_tr.report);
        if let Some(cmd) = res_tr.cmd {
            item.commands.push(cmd);
        }
        if let Some(trigger) = res_tr.trigger {
            item.triggers.push(trigger);
        }
        if let Some(timer) = res_tr.timer {
            item.timers.push(timer);
        }
    }

    item
}

fn finalize_action_status(item: &mut MappedActionItem) {
    let (mut supported, mut partial, mut unsupported, mut csharp) =
        (0usize, 0usize, 0usize, 0usize);
    for r in &item.sub_action_reports {
        match r.status {
            SupportStatus::Supported => supported += 1,
            SupportStatus::Partial => partial += 1,
            SupportStatus::CSharp => {
                csharp += 1;
                item.has_csharp = true;
            }
            SupportStatus::Unsupported => unsupported += 1,
        }
    }
    for r in &item.trigger_reports {
        match r.status {
            SupportStatus::Supported => supported += 1,
            SupportStatus::Partial => partial += 1,
            SupportStatus::CSharp => {
                csharp += 1;
                item.has_csharp = true;
            }
            SupportStatus::Unsupported => unsupported += 1,
        }
    }
    let total = supported + partial + unsupported + csharp;
    item.status = if total == 0 {
        SupportStatus::Supported
    } else if csharp > 0 && supported == 0 && partial == 0 && unsupported == 0 {
        SupportStatus::CSharp
    } else if unsupported > 0 && supported == 0 && partial == 0 && csharp == 0 {
        SupportStatus::Unsupported
    } else if partial == 0 && unsupported == 0 && csharp == 0 {
        SupportStatus::Supported
    } else {
        SupportStatus::Partial
    };
}

fn flatten_and_map_sub_actions(
    subs: &[SBSubAction],
    act_id: &str,
    act_name: &str,
    group_prefix: &str,
    opts: &MapOptions,
    next_idx: &mut usize,
) -> (
    Vec<BotSubActionDef>,
    Vec<SubActionReport>,
    Vec<ImportedCSharpScript>,
    Vec<String>,
) {
    let mut mapped = Vec::new();
    let mut reports = Vec::new();
    let mut cs_scripts = Vec::new();
    let mut notes = Vec::new();

    for sa in subs {
        let src_type = normalize_sb_ident(&sa.kind.as_string());
        if is_group_container_sub_action(&src_type, sa) {
            let grp_name = sa.name.trim();
            let next_prefix = if !grp_name.is_empty() {
                if !group_prefix.is_empty() {
                    format!("{group_prefix} / {grp_name}")
                } else {
                    grp_name.to_string()
                }
            } else {
                group_prefix.to_string()
            };

            if raw_bool(&sa.raw, &["random"]) == Some(true) && !sa.sub_actions.is_empty() {
                let mut child_idx = 0usize;
                let (c_mapped, c_reps, c_scripts, c_notes) = flatten_and_map_sub_actions(
                    &sa.sub_actions,
                    act_id,
                    act_name,
                    "",
                    opts,
                    &mut child_idx,
                );
                cs_scripts.extend(c_scripts);
                notes.extend(c_notes);
                let step_idx = *next_idx;
                *next_idx += 1;
                let mut disp_name = if grp_name.is_empty() {
                    "Random Group".to_string()
                } else {
                    grp_name.to_string()
                };
                if !group_prefix.is_empty() {
                    disp_name = format!("{group_prefix} → {disp_name}");
                }
                let sa_id = if sa.id.trim().is_empty() {
                    format!("{act_id}-sa-{}", step_idx + 1)
                } else {
                    sa.id.trim().to_string()
                };
                let mut status = SupportStatus::Supported;
                let mut unsupported_children = 0usize;
                for cr in &c_reps {
                    if cr.status != SupportStatus::Supported {
                        status = SupportStatus::Partial;
                    }
                    if cr.status == SupportStatus::Unsupported {
                        unsupported_children += 1;
                    }
                    unsupported_children += cr.unsupported_children;
                }
                let note = if status != SupportStatus::Supported {
                    format!("{disp_name}: some random group branches have caveats or require C# sidecar")
                } else {
                    String::new()
                };
                reports.push(SubActionReport {
                    index: step_idx,
                    source_name: disp_name,
                    source_type: sa.kind.as_string(),
                    target_kind: "random_group".to_string(),
                    status,
                    note,
                    csharp: None,
                    unsupported_children,
                });
                if !c_mapped.is_empty() {
                    mapped.push(BotSubActionDef {
                        id: sa_id,
                        kind: "random_group".to_string(),
                        enabled: sa.is_enabled(),
                        weight: sa.weight,
                        sub_actions: c_mapped,
                        ..Default::default()
                    });
                }
                continue;
            }

            let (c_mapped, c_reps, c_scripts, c_notes) = flatten_and_map_sub_actions(
                &sa.sub_actions,
                act_id,
                act_name,
                &next_prefix,
                opts,
                next_idx,
            );
            mapped.extend(c_mapped);
            reports.extend(c_reps);
            cs_scripts.extend(c_scripts);
            notes.extend(c_notes);
            continue;
        }

        let step_idx = *next_idx;
        *next_idx += 1;
        let (mapped_sa, rep, nested_cs) =
            map_sub_action_with_nested(step_idx, act_id, act_name, group_prefix, sa, opts);
        if let Some(ref cs) = rep.csharp {
            cs_scripts.push(cs.clone());
        }
        cs_scripts.extend(nested_cs);
        if !rep.note.is_empty() && rep.status != SupportStatus::Supported {
            notes.push(rep.note.clone());
        }
        reports.push(rep);
        if let Some(mut msa) = mapped_sa {
            if sa.weight > 0.0 && msa.weight <= 0.0 {
                msa.weight = sa.weight;
            }
            mapped.push(msa);
        }
    }

    (mapped, reports, cs_scripts, notes)
}

fn is_group_container_sub_action(norm_type: &str, sa: &SBSubAction) -> bool {
    if sa.kind.has_int && sa.kind.int == 99900 {
        return true;
    }
    matches_any_sub_type(norm_type, &["core.group", "subactiongroup", "group"])
}

fn map_sub_action_with_nested(
    idx: usize,
    act_id: &str,
    act_name: &str,
    group_prefix: &str,
    sa: &SBSubAction,
    opts: &MapOptions,
) -> (
    Option<BotSubActionDef>,
    SubActionReport,
    Vec<ImportedCSharpScript>,
) {
    let src_type = normalize_sb_ident(&sa.kind.as_string());
    let mut src_name = sa.name.trim().to_string();
    if src_name.is_empty() {
        src_name = friendly_sb_step_name(sa, &src_type);
    }
    if src_name.is_empty() {
        src_name = sa.kind.as_string();
    }
    if src_name.is_empty() {
        src_name = format!("Step {}", idx + 1);
    }
    if !group_prefix.is_empty() {
        src_name = format!("{group_prefix} → {src_name}");
    }
    let sa_id = if sa.id.trim().is_empty() {
        format!("{act_id}-sa-{}", idx + 1)
    } else {
        sa.id.trim().to_string()
    };
    let mut base = BotSubActionDef {
        id: sa_id.clone(),
        enabled: sa.is_enabled(),
        ..Default::default()
    };
    let mut rep = SubActionReport {
        index: idx,
        source_name: src_name.clone(),
        source_type: sa.kind.as_string(),
        ..Default::default()
    };

    // 1. Execute C# Method (99998) and Execute C# Code (99999).
    if is_csharp_method_sub_action(&src_type, sa) {
        let method = raw_string(&sa.raw, &["method", "methodName"])
            .trim()
            .to_string();
        let exec_code_id = raw_string(&sa.raw, &["executeCodeId", "codeId"])
            .trim()
            .to_string();
        let script_id = if exec_code_id.is_empty() {
            sa_id
        } else {
            exec_code_id
        };
        let sub_name = if method.is_empty() {
            src_name
        } else {
            format!("Execute C# Method: {method}")
        };
        let cs = ImportedCSharpScript {
            id: script_id.clone(),
            action_id: act_id.to_string(),
            action_name: act_name.to_string(),
            sub_action_name: sub_name,
            code: String::new(),
            references: Vec::new(),
            line_count: 0,
        };
        rep.csharp = Some(cs);
        rep.status = SupportStatus::CSharp;
        let plugin_uuid = opts.csharp_plugin_uuid.trim();
        if !plugin_uuid.is_empty() {
            base.kind = "plugin_action".to_string();
            base.plugin_uuid = plugin_uuid.to_string();
            base.plugin_action_id = "run_csharp_method".to_string();
            base.params.insert("script_id".to_string(), script_id);
            base.params.insert("method".to_string(), method.clone());
            if raw_bool(&sa.raw, &["saveResultToVariable"]) == Some(true) {
                let save_var = raw_string(&sa.raw, &["saveToVariable", "variableName"]);
                if !save_var.trim().is_empty() {
                    base.params
                        .insert("save_result_var".to_string(), save_var.trim().to_string());
                }
            }
            rep.target_kind = "plugin_action".to_string();
            rep.status = SupportStatus::Supported;
            rep.note = format!("Execute C# Method {method}() bound to C# sidecar plugin");
            return (Some(base), rep, Vec::new());
        }
        rep.target_kind = "csharp".to_string();
        rep.note = if method.is_empty() {
            "Execute C# Method — requires the optional C# Sidecar or manual port".to_string()
        } else {
            format!(
                "Execute C# Method {method}() — requires the optional C# Sidecar or manual port"
            )
        };
        return (None, rep, Vec::new());
    }

    if is_csharp_sub_action(&src_type, sa) {
        let mut code = raw_string(&sa.raw, &["code", "source", "script"]);
        if code.trim().is_empty() {
            let b64 = raw_string(&sa.raw, &["byteCode", "bytecode"]);
            let trimmed = b64.trim();
            if !trimmed.is_empty() {
                if let Ok(decoded) = decode_base64_flexible(&strip_whitespace(trimmed.as_bytes())) {
                    code = String::from_utf8_lossy(&decoded).into_owned();
                }
            }
        }
        let refs = raw_string_slice(&sa.raw, &["references", "assemblies"]);
        let lines = count_code_lines(&code);
        let script_id = sa_id;
        let cs = ImportedCSharpScript {
            id: script_id.clone(),
            action_id: act_id.to_string(),
            action_name: act_name.to_string(),
            sub_action_name: src_name.clone(),
            code,
            references: refs,
            line_count: lines,
        };
        rep.csharp = Some(cs);
        rep.status = SupportStatus::CSharp;
        let plugin_uuid = opts.csharp_plugin_uuid.trim();
        if !plugin_uuid.is_empty() {
            base.kind = "plugin_action".to_string();
            base.plugin_uuid = plugin_uuid.to_string();
            base.plugin_action_id = "run_csharp_script".to_string();
            base.params.insert("script_id".to_string(), script_id);
            base.params.insert("script_name".to_string(), src_name);
            if raw_bool(&sa.raw, &["saveResultToVariable"]) == Some(true) {
                let save_var = raw_string(&sa.raw, &["saveToVariable", "variableName"]);
                if !save_var.trim().is_empty() {
                    base.params
                        .insert("save_result_var".to_string(), save_var.trim().to_string());
                }
            }
            rep.target_kind = "plugin_action".to_string();
            rep.status = SupportStatus::Supported;
            rep.note = format!("Execute C# Code ({lines} lines) bound to C# sidecar plugin");
            return (Some(base), rep, Vec::new());
        }
        rep.target_kind = "csharp".to_string();
        rep.note = format!(
            "Execute C# Code ({lines} lines) — requires the optional C# Sidecar or manual port"
        );
        return (None, rep, Vec::new());
    }

    // 2. Match known Streamer.bot sub-action types.
    let t_int = sa.kind.has_int.then_some(sa.kind.int);

    // Send chat message (10, 560)
    if matches!(t_int, Some(10 | 560))
        || matches_any_sub_type(
            &src_type,
            &[
                "twitch.chat.sendmessage",
                "twitch.chat.sendannouncement",
                "twitch.chat.replytomessage",
                "replytomessage",
                "youtube.chat.sendmessage",
                "kick.chat.sendmessage",
                "core.chat.sendmessage",
                "sendmessage",
                "sendchat",
                "chat.sendmessage",
            ],
        )
        || (src_type.is_empty()
            && !raw_string(&sa.raw, &["message"]).is_empty()
            && raw_string(&sa.raw, &["voice", "voiceAlias"]).is_empty())
    {
        let plat = detect_platform_from_type(&src_type, &sa.raw);
        let text = normalize_template(&raw_string(&sa.raw, &["message", "text"]));
        let mut as_announcement = src_type.contains("announcement");
        if let Some(b) = raw_bool(&sa.raw, &["asAnnouncement", "announcement"]) {
            as_announcement = b;
        }
        let send_as = if let Some(use_bot) = raw_bool(&sa.raw, &["useBot", "bot"]) {
            if use_bot {
                "bot"
            } else {
                "broadcaster"
            }
        } else {
            match raw_string(&sa.raw, &["preferredAccount"])
                .trim()
                .to_ascii_lowercase()
                .as_str()
            {
                "1" | "bot" => "bot",
                "0" | "broadcaster" => "broadcaster",
                _ => "",
            }
        };
        base.kind = "send_chat".to_string();
        base.platform = plat;
        base.channel = normalize_template(&raw_string(&sa.raw, &["channel"]));
        base.reply_to_message_id =
            normalize_template(&raw_string(&sa.raw, &["replyId", "replyToMessageId"]));
        base.text = text;
        base.as_announcement = as_announcement;
        if as_announcement {
            base.announcement_color = raw_string(&sa.raw, &["color", "announcementColor"]);
        }
        base.send_as = send_as.to_string();
        rep.target_kind = "send_chat".to_string();
        rep.status = SupportStatus::Supported;
        return (Some(base), rep, Vec::new());
    }

    // Speak TTS (601)
    if t_int == Some(601)
        || matches_any_sub_type(
            &src_type,
            &[
                "speakerbot.speak",
                "core.tts",
                "core.tts.speak",
                "tts.speak",
                "speak",
                "texttospeech",
            ],
        )
    {
        base.kind = "speak_tts".to_string();
        base.text = normalize_template(&raw_string(&sa.raw, &["message", "text", "speak", "tts"]));
        base.voice_id = raw_string(&sa.raw, &["alias", "voiceId", "voiceAlias", "voice"]);
        if let Some(spd) = raw_float(&sa.raw, &["speed", "rate"]) {
            if spd > 0.0 {
                base.speed = spd as f32;
            }
        }
        rep.target_kind = "speak_tts".to_string();
        rep.status = SupportStatus::Supported;
        return (Some(base), rep, Vec::new());
    }

    // Play Sound (1)
    if t_int == Some(1)
        || matches_any_sub_type(
            &src_type,
            &[
                "core.sounds.playsound",
                "playsound",
                "sound.play",
                "core.sounds.playsoundfromfolder",
            ],
        )
    {
        base.kind = "play_sound".to_string();
        base.sound_path = raw_string(
            &sa.raw,
            &["soundFile", "fileName", "path", "file", "folder"],
        );
        if let Some(mut vol) = raw_float(&sa.raw, &["volume"]) {
            if vol > 0.0 {
                if vol > 2.0 {
                    vol /= 100.0;
                }
                base.sound_volume = vol as f32;
            }
        }
        rep.target_kind = "play_sound".to_string();
        if src_type.contains("folder") {
            rep.status = SupportStatus::Partial;
            rep.note = format!(
                "{src_name}: Play Sound From Folder mapped to Play Sound; select a specific audio file"
            );
        } else {
            rep.status = SupportStatus::Supported;
        }
        return (Some(base), rep, Vec::new());
    }

    // Delay (1002)
    if t_int == Some(1002) || matches_any_sub_type(&src_type, &["core.delay", "delay", "wait"]) {
        base.kind = "delay".to_string();
        rep.target_kind = "delay".to_string();
        let raw_expr = raw_string(&sa.raw, &["delayMs", "ms", "value", "delay"]);
        let trimmed = raw_expr.trim();
        if !trimmed.is_empty() && (trimmed.contains('%') || contains_dollar_math(trimmed)) {
            base.delay_expr = normalize_template(trimmed);
            rep.status = SupportStatus::Supported;
            return (Some(base), rep, Vec::new());
        }
        let (ms, is_random) = resolve_delay_ms(&sa.raw);
        base.delay_ms = ms;
        if is_random {
            rep.status = SupportStatus::Partial;
            rep.note = format!("{src_name}: random delay mapped to fixed {ms} ms");
        } else {
            rep.status = SupportStatus::Supported;
        }
        return (Some(base), rep, Vec::new());
    }

    // Set Argument / Global Set (122, 123)
    if matches!(t_int, Some(122 | 123))
        || matches_any_sub_type(
            &src_type,
            &[
                "core.arguments.setargument",
                "setargument",
                "core.globals.globalset",
                "globalset",
                "setglobal",
                "core.globals.userglobalset",
                "userglobalset",
                "setuserglobal",
            ],
        )
    {
        let (m, r) =
            map_set_var_sub_action(base, rep, &src_type, &src_name, &sa.raw, t_int == Some(122));
        return (Some(m), r, Vec::new());
    }

    // Global Get (121)
    if t_int == Some(121)
        || matches_any_sub_type(
            &src_type,
            &[
                "core.globals.globalget",
                "globalget",
                "getglobal",
                "core.globals.userglobalget",
                "userglobalget",
                "getuserglobal",
            ],
        )
    {
        let src_var = normalize_template(&raw_string(
            &sa.raw,
            &[
                "variableName",
                "globalName",
                "sourceVariable",
                "name",
                "key",
            ],
        ))
        .trim()
        .trim_matches('%')
        .to_string();
        let mut dst_var = normalize_template(&raw_string(
            &sa.raw,
            &[
                "destinationVariable",
                "outputVariable",
                "argumentName",
                "targetVariable",
            ],
        ));
        let is_user = src_type.contains("user");
        if dst_var.is_empty() && !src_var.is_empty() {
            dst_var = if is_user {
                format!("user_{src_var}")
            } else {
                format!("global_{src_var}")
            };
        }
        let prefix = if is_user {
            "user"
        } else if raw_bool(&sa.raw, &["persisted", "persistent"]) == Some(false) {
            "session"
        } else {
            "global"
        };
        base.kind = "set_var".to_string();
        base.scope = "arg".to_string();
        base.key = dst_var.clone();
        if !src_var.is_empty() {
            base.value = format!("%{prefix}.{src_var}%");
        }
        let def_val = raw_string(&sa.raw, &["defaultValue"]);
        if !def_val.is_empty() {
            base.default_value = normalize_template(&def_val);
        }
        rep.target_kind = "set_var".to_string();
        if src_var.is_empty() || dst_var.is_empty() {
            rep.status = SupportStatus::Partial;
            rep.note = format!("{src_name}: missing global/destination variable name");
        } else {
            rep.status = SupportStatus::Supported;
        }
        return (Some(base), rep, Vec::new());
    }

    // Math
    if matches_any_sub_type(&src_type, &["core.arguments.math", "math"]) {
        let dst_var = normalize_template(&raw_string(
            &sa.raw,
            &[
                "destinationVariable",
                "outputVariable",
                "variableName",
                "key",
            ],
        ));
        let mut expr = normalize_template(&raw_string(
            &sa.raw,
            &["expression", "equation", "formula", "value", "input"],
        ));
        if !expr.is_empty() && !expr.contains("$math(") {
            expr = format!("$math({expr})$");
        }
        base.kind = "set_var".to_string();
        base.scope = "arg".to_string();
        base.key = dst_var.clone();
        base.value = expr.clone();
        rep.target_kind = "set_var".to_string();
        if dst_var.is_empty() || expr.is_empty() {
            rep.status = SupportStatus::Partial;
            rep.note = format!("{src_name}: missing math variable or expression");
        } else {
            rep.status = SupportStatus::Supported;
        }
        return (Some(base), rep, Vec::new());
    }

    // RandomNumber
    if matches_any_sub_type(
        &src_type,
        &[
            "core.arguments.randomnumber",
            "randomnumber",
            "core.randomnumber",
        ],
    ) {
        let mut dst_var = normalize_template(&raw_string(
            &sa.raw,
            &[
                "destinationVariable",
                "outputVariable",
                "variableName",
                "key",
            ],
        ));
        if dst_var.is_empty() {
            dst_var = "randomNumber".to_string();
        }
        let min_v = raw_int(&sa.raw, &["min", "minValue"]).unwrap_or(1);
        let max_v = raw_int(&sa.raw, &["max", "maxValue"]).unwrap_or(100);
        base.kind = "set_var".to_string();
        base.scope = "arg".to_string();
        base.key = dst_var;
        base.value = format!("%random({min_v},{max_v})%");
        rep.target_kind = "set_var".to_string();
        rep.status = SupportStatus::Supported;
        return (Some(base), rep, Vec::new());
    }

    // Remove Argument
    if matches_any_sub_type(
        &src_type,
        &[
            "core.arguments.remove",
            "core.arguments.unset",
            "removeargument",
            "unsetargument",
        ],
    ) {
        base.kind = "set_var".to_string();
        base.scope = "arg".to_string();
        base.key = normalize_template(&raw_string(&sa.raw, &["variableName", "name", "key"]));
        base.delete = true;
        rep.target_kind = "set_var".to_string();
        if base.key.is_empty() {
            rep.status = SupportStatus::Partial;
            rep.note = format!("{src_name}: missing variable name");
        } else {
            rep.status = SupportStatus::Supported;
        }
        return (Some(base), rep, Vec::new());
    }

    // Comment (1009)
    if t_int == Some(1009) || matches_any_sub_type(&src_type, &["core.logic.comment", "comment"]) {
        base.kind = "comment".to_string();
        base.text = raw_string(&sa.raw, &["comment", "text", "value", "message"]);
        base.comment_color =
            normalize_comment_color(&raw_string(&sa.raw, &["color", "highlightColor"]));
        rep.target_kind = "comment".to_string();
        rep.status = SupportStatus::Supported;
        return (Some(base), rep, Vec::new());
    }

    // System Log (1020)
    if t_int == Some(1020)
        || matches_any_sub_type(&src_type, &["core.system.log", "core.log", "log"])
    {
        base.kind = "comment".to_string();
        base.operation = "log".to_string();
        base.text = normalize_template(&raw_string(&sa.raw, &["message", "text", "log", "value"]));
        rep.target_kind = "comment".to_string();
        rep.status = SupportStatus::Supported;
        return (Some(base), rep, Vec::new());
    }

    // Toast Notification (1024)
    if t_int == Some(1024)
        || matches_any_sub_type(
            &src_type,
            &[
                "core.system.toastnotification",
                "toastnotification",
                "toast",
            ],
        )
    {
        base.kind = "notification".to_string();
        base.title = normalize_template(&raw_string(&sa.raw, &["title", "heading"]));
        base.text = normalize_template(&raw_string(&sa.raw, &["text", "message", "body"]));
        rep.target_kind = "notification".to_string();
        rep.status = SupportStatus::Supported;
        return (Some(base), rep, Vec::new());
    }

    // File I/O (3, 5, 1006, 1021, 1039, 1040)
    if matches!(t_int, Some(3 | 5 | 1006 | 1021 | 1039 | 1040))
        || matches_any_sub_type(
            &src_type,
            &[
                "core.fileio.readrandomlinefromfile",
                "readrandomlinefromfile",
                "readrandomline",
                "core.fileio.readspecificlinefromfile",
                "readspecificlinefromfile",
                "core.fileio.readlinesfromfile",
                "readlinesfromfile",
                "core.fileio.readfromfile",
                "readfromfile",
                "core.fileio.writetofile",
                "writetofile",
                "core.fileio.appendtofile",
                "appendtofile",
                "core.fileio.fileexists",
                "fileexists",
                "core.fileio.folderexists",
                "folderexists",
            ],
        )
    {
        let (m, r) = map_file_io_sub_action(base, rep, &src_type, &src_name, sa, &sa.raw);
        return (Some(m), r, Vec::new());
    }

    // Bot Control (8, 9, 553, 558, 1004, 1013)
    if matches!(t_int, Some(8 | 9 | 553 | 558 | 1004 | 1013))
        || matches_any_sub_type(
            &src_type,
            &[
                "core.actions.setactionstate",
                "setactionstate",
                "enableaction",
                "disableaction",
                "core.actions.setactiongroupstate",
                "setactiongroupstate",
                "enableactiongroup",
                "disableactiongroup",
                "core.commands.setcommandstate",
                "setcommandstate",
                "enablecommand",
                "disablecommand",
                "core.commands.getcommands",
                "getcommands",
                "core.timers.settimerstate",
                "settimerstate",
                "enabletimer",
                "disabletimer",
                "core.groups.addusertogroup",
                "addusertogroup",
                "core.groups.removeuserfromgroup",
                "removeuserfromgroup",
                "core.groups.useringroup",
                "useringroup",
                "core.groups.cleargroup",
                "cleargroup",
                "core.actions.pausequeue",
                "pausequeue",
                "core.actions.resumequeue",
                "resumequeue",
                "core.actions.clearqueue",
                "clearqueue",
                "core.actions.pauseallqueues",
                "pauseallqueues",
                "core.actions.resumeallqueues",
                "resumeallqueues",
            ],
        )
    {
        let (m, r) = map_bot_control_sub_action(base, rep, &src_type, &src_name, sa, &sa.raw);
        return (Some(m), r, Vec::new());
    }

    // Quotes (1000, 1036, 1037)
    if matches!(t_int, Some(1000 | 1036 | 1037))
        || matches_any_sub_type(
            &src_type,
            &[
                "core.quotes.getquote",
                "core.quotes.addquote",
                "core.quotes.deletequote",
                "getquote",
                "addquote",
                "deletequote",
            ],
        )
    {
        let (m, r) = map_quote_sub_action(base, rep, &src_type, sa, &sa.raw);
        return (Some(m), r, Vec::new());
    }

    // Input Dialog (1023)
    if t_int == Some(1023)
        || matches_any_sub_type(&src_type, &["core.system.inputdialog", "inputdialog"])
    {
        base.kind = "input_dialog".to_string();
        base.title = normalize_template(&raw_string(&sa.raw, &["title", "heading"]));
        base.text = normalize_template(&raw_string(&sa.raw, &["prompt", "text", "message"]));
        base.default_value = normalize_template(&raw_string(
            &sa.raw,
            &["originalText", "defaultValue", "value"],
        ));
        base.save_var = normalize_template(&raw_string(
            &sa.raw,
            &["variableName", "destinationVariable", "saveVar"],
        ));
        rep.target_kind = "input_dialog".to_string();
        rep.status = SupportStatus::Supported;
        return (Some(base), rep, Vec::new());
    }

    // Run a Program (6)
    if t_int == Some(6)
        || matches_any_sub_type(
            &src_type,
            &["core.system.runaprogram", "runaprogram", "runprogram"],
        )
    {
        base.kind = "run_program".to_string();
        base.enabled = false;
        base.approved = false;
        base.file_path = normalize_template(&raw_string(
            &sa.raw,
            &["program", "file", "fileName", "path", "target"],
        ));
        base.program_args = normalize_template(&raw_string(&sa.raw, &["arguments", "args"]));
        base.working_dir =
            normalize_template(&raw_string(&sa.raw, &["workingDirectory", "workingDir"]));
        if let Some(w) = raw_bool(&sa.raw, &["waitForExit", "wait"]) {
            base.wait_for_exit = w;
        }
        base.save_var =
            normalize_template(&raw_string(&sa.raw, &["variableName", "outputVariable"]));
        rep.target_kind = "run_program".to_string();
        rep.status = SupportStatus::Partial;
        rep.note = format!(
            "{src_name}: Run Program imported disabled for security; requires AllowRunProgram opt-in and step approval"
        );
        return (Some(base), rep, Vec::new());
    }

    // Stream Deck Visuals (11001, 11002, 11008)
    if matches!(t_int, Some(11001 | 11002 | 11008))
        || matches_any_sub_type(
            &src_type,
            &[
                "streamdeck.settitle",
                "streamdeck.setbackgroundcolor",
                "streamdeck.setvalue",
            ],
        )
    {
        let (m, r) = map_deck_visual_sub_action(base, rep, &src_type, &src_name, sa, &sa.raw);
        return (Some(m), r, Vec::new());
    }

    // Discord Webhook (7001)
    if t_int == Some(7001)
        || matches_any_sub_type(
            &src_type,
            &[
                "discord.sendwebhook",
                "discord.basicwebhook",
                "senddiscordwebhook",
                "discordwebhook",
            ],
        )
    {
        let (m, r) = map_discord_webhook_sub_action(base, rep, &src_name, &sa.raw);
        return (Some(m), r, Vec::new());
    }

    // Global / User Global Increment
    if matches_any_sub_type(
        &src_type,
        &[
            "core.globals.globalincrement",
            "globalincrement",
            "core.globals.userglobalincrement",
            "userglobalincrement",
        ],
    ) {
        let scope = if src_type.contains("user") {
            "user_persistent"
        } else if raw_bool(&sa.raw, &["persisted", "persistent"]) == Some(false) {
            "global_ephemeral"
        } else {
            "global_persistent"
        };
        let delta = raw_float(&sa.raw, &["value", "delta", "increment", "amount"])
            .filter(|&d| d != 0.0)
            .unwrap_or(1.0);
        base.kind = "inc_var".to_string();
        base.scope = scope.to_string();
        base.key = normalize_template(&raw_string(
            &sa.raw,
            &["variableName", "name", "key", "varName"],
        ));
        base.delta = delta;
        rep.target_kind = "inc_var".to_string();
        rep.status = SupportStatus::Supported;
        return (Some(base), rep, Vec::new());
    }

    // Regex match / replace
    if matches_any_sub_type(
        &src_type,
        &[
            "core.arguments.regexmatch",
            "core.arguments.regexreplace",
            "regexmatch",
            "regexreplace",
        ],
    ) {
        let mode = if src_type.contains("replace") {
            "regex_replace"
        } else {
            "regex_extract"
        };
        base.kind = "set_var".to_string();
        base.scope = "arg".to_string();
        base.key = normalize_template(&raw_string(
            &sa.raw,
            &[
                "destinationVariable",
                "outputVariable",
                "variableName",
                "key",
            ],
        ));
        base.value = normalize_template(&raw_string(&sa.raw, &["source", "input", "value"]));
        base.value_mode = mode.to_string();
        base.regex_pattern = raw_string(&sa.raw, &["pattern", "regex"]);
        base.regex_output =
            normalize_template(&raw_string(&sa.raw, &["replacement", "output", "replace"]));
        rep.target_kind = "set_var".to_string();
        rep.status = SupportStatus::Supported;
        return (Some(base), rep, Vec::new());
    }

    // If/Else (120)
    if t_int == Some(120)
        || matches_any_sub_type(
            &src_type,
            &["core.logic.ifelse", "ifelse", "logic.ifelse", "logicifelse"],
        )
    {
        return map_if_else_sub_action(base, rep, act_id, act_name, sa, opts);
    }

    // While (128)
    if t_int == Some(128)
        || matches_any_sub_type(&src_type, &["core.logic.while", "while", "logic.while"])
    {
        return map_while_sub_action(base, rep, act_id, act_name, sa, opts);
    }

    // Break (124)
    if t_int == Some(124)
        || matches_any_sub_type(&src_type, &["core.logic.break", "break", "logic.break"])
    {
        base.kind = "break".to_string();
        rep.target_kind = "break".to_string();
        rep.status = SupportStatus::Supported;
        return (Some(base), rep, Vec::new());
    }

    // Run Action (4)
    if t_int == Some(4) || matches_any_sub_type(&src_type, &["core.actions.runaction", "runaction"])
    {
        let target = raw_string(&sa.raw, &["actionId", "targetActionId", "actionName"]);
        base.kind = "run_action".to_string();
        base.target_action_id = target.clone();
        rep.target_kind = "run_action".to_string();
        if target.is_empty() {
            rep.status = SupportStatus::Partial;
            rep.note = format!("{src_name}: Run Action missing target action ID");
        } else {
            rep.status = SupportStatus::Supported;
        }
        return (Some(base), rep, Vec::new());
    }

    // HTTP Request / Fetch URL (1007)
    if t_int == Some(1007)
        || matches_any_sub_type(
            &src_type,
            &[
                "core.network.fetchurl",
                "fetchurl",
                "httprequest",
                "core.network.httprequest",
            ],
        )
    {
        let mut method = raw_string(&sa.raw, &["method"]).trim().to_ascii_uppercase();
        if method.is_empty() {
            method = "GET".to_string();
        }
        base.kind = "http_request".to_string();
        base.method = method;
        base.url = normalize_template(&raw_string(&sa.raw, &["url", "uri"]));
        base.body = normalize_template(&raw_string(&sa.raw, &["body", "content", "payload"]));
        base.headers = raw_string_map(&sa.raw, &["headers"]);
        base.save_var = raw_string(&sa.raw, &["variableName", "parseVar", "saveVar"]);
        if let Some(pj) = raw_bool(&sa.raw, &["parseAsJson", "parseJson"]) {
            base.parse_json = pj;
        }
        rep.target_kind = "http_request".to_string();
        rep.status = SupportStatus::Supported;
        return (Some(base), rep, Vec::new());
    }

    // OBS (30, 33, 34, 38, 39, 43, 46)
    if matches!(t_int, Some(30 | 33 | 34 | 38 | 39 | 43 | 46))
        || src_type.starts_with("obs.")
        || src_type.contains(".obs.")
    {
        let (m, r) = map_obs_sub_action(base, rep, &src_type, &src_name, sa, &sa.raw);
        return (m, r, Vec::new());
    }

    // Twitch numeric Announcement (23)
    if t_int == Some(23) {
        base.kind = "platform_action".to_string();
        base.platform = "twitch".to_string();
        base.operation = "announcement".to_string();
        base.text = normalize_template(&raw_string(&sa.raw, &["text", "message"]));
        base.announcement_color = map_sb_announcement_color(&sa.raw);
        if let Some(use_bot) = raw_bool(&sa.raw, &["useBot", "bot"]) {
            base.send_as = if use_bot {
                "bot".to_string()
            } else {
                "broadcaster".to_string()
            };
        }
        rep.target_kind = "platform_action".to_string();
        rep.status = SupportStatus::Supported;
        return (Some(base), rep, Vec::new());
    }

    // Moderation (20)
    if t_int == Some(20)
        || matches_any_sub_type(
            &src_type,
            &[
                "twitch.moderation.timeoutuser",
                "twitch.moderation.banuser",
                "twitch.moderation.unbanuser",
                "twitch.moderation.deletemessage",
                "youtube.moderation.timeoutuser",
                "youtube.moderation.banuser",
                "youtube.moderation.deletemessage",
                "kick.moderation.timeoutuser",
                "kick.moderation.banuser",
                "kick.moderation.unbanuser",
                "kick.moderation.deletemessage",
                "moderation.timeout",
                "moderation.ban",
                "moderation.unban",
                "moderation.delete",
            ],
        )
    {
        let (m, r) = map_moderate_sub_action(base, rep, &src_type, sa, &sa.raw);
        return (Some(m), r, Vec::new());
    }

    // Twitch Broadcaster Info (21)
    if t_int == Some(21)
        || matches_any_sub_type(
            &src_type,
            &[
                "twitch.user.addbroadcasterinfo",
                "addbroadcasterinfo",
                "getbroadcasterinfo",
            ],
        )
    {
        base.kind = "platform_action".to_string();
        base.platform = "twitch".to_string();
        base.operation = "broadcaster_info".to_string();
        rep.target_kind = "platform_action".to_string();
        rep.status = SupportStatus::Supported;
        return (Some(base), rep, Vec::new());
    }

    // Twitch Add Target Info (50)
    if t_int == Some(50)
        || matches_any_sub_type(
            &src_type,
            &["twitch.user.addtargetinfo", "addtargetinfo", "getuserinfo"],
        )
    {
        base.kind = "platform_action".to_string();
        base.platform = "twitch".to_string();
        base.operation = "lookup_user".to_string();
        base.target = normalize_template(&raw_string(
            &sa.raw,
            &["userLogin", "userName", "target", "input"],
        ));
        rep.target_kind = "platform_action".to_string();
        rep.status = SupportStatus::Supported;
        return (Some(base), rep, Vec::new());
    }

    // Twitch Follow Age (51)
    if t_int == Some(51)
        || matches_any_sub_type(
            &src_type,
            &[
                "twitch.user.getfollowage",
                "twitch.user.getfollowageinfo",
                "getfollowage",
                "getfollowageinfo",
                "followage",
            ],
        )
    {
        base.kind = "platform_action".to_string();
        base.platform = "twitch".to_string();
        base.operation = "follow_age".to_string();
        base.target = normalize_template(&raw_string(
            &sa.raw,
            &["userLogin", "userName", "target", "input"],
        ));
        rep.target_kind = "platform_action".to_string();
        rep.status = SupportStatus::Supported;
        return (Some(base), rep, Vec::new());
    }

    // Platform actions (12, 13, 14, 16, 17, 19, 22, 24, 28, 29, 52, 211, 500, 506, 550)
    if matches!(
        t_int,
        Some(12 | 13 | 14 | 16 | 17 | 19 | 22 | 24 | 28 | 29 | 52 | 211 | 500 | 506 | 550)
    ) || matches_any_sub_type(
        &src_type,
        &[
            "twitch.user.sendshoutout",
            "twitch.channel.createclip",
            "twitch.channel.createstreammarker",
            "twitch.channel.settitle",
            "twitch.channel.setcategory",
            "twitch.channel.setgame",
            "twitch.chat.sendwhisper",
            "twitch.moderation.warnuser",
            "twitch.moderation.addvip",
            "twitch.moderation.removevip",
            "twitch.moderation.addmoderator",
            "twitch.moderation.removemoderator",
            "twitch.polls.create",
            "twitch.polls.terminate",
            "twitch.polls.archive",
            "twitch.predictions.create",
            "twitch.predictions.resolve",
            "twitch.predictions.cancel",
            "twitch.predictions.lock",
            "twitch.rewards.updatecost",
            "twitch.rewards.updatetitle",
            "twitch.rewards.updateprompt",
            "twitch.rewards.updatecooldown",
            "twitch.rewards.updatebackgroundcolor",
            "twitch.rewards.setenabled",
            "twitch.rewards.setpaused",
            "twitch.rewards.updatereward",
            "twitch.rewards.groupsetenabled",
            "rewardgroupsetenabled",
            "enablereward",
            "disablereward",
            "pausereward",
            "unpausereward",
            "twitch.chat.clearchat",
            "clearchat",
            "twitch.chat.slowmode",
            "twitch.chat.emoteonly",
            "twitch.chat.followeronly",
            "twitch.chat.subonly",
            "twitch.chat.uniquechat",
            "twitch.moderation.shieldmode",
            "shieldmode",
            "twitch.channel.runcommercial",
            "runcommercial",
            "twitch.channel.startraid",
            "twitch.channel.cancelraid",
            "startraid",
            "cancelraid",
            "twitch.user.addrandomusers",
            "twitch.user.addpresentuser",
            "twitch.channel.addviewercount",
            "twitch.channel.getfollowercount",
            "twitch.user.getteaminfo",
            "youtube.broadcast.updatetitle",
            "youtube.channel.updatetitle",
            "youtube.broadcast.adbreak",
            "youtube.channel.adbreak",
            "youtube.adbreak",
            "kick.channel.adbreak",
            "kick.adbreak",
        ],
    ) {
        let (m, r) = map_platform_action_sub_action(base, rep, &src_type, sa, &sa.raw);
        return (Some(m), r, Vec::new());
    }

    // Redemption status
    if matches_any_sub_type(
        &src_type,
        &[
            "twitch.rewards.updateredemptionstatus",
            "updateredemptionstatus",
        ],
    ) {
        let raw_status = raw_string(&sa.raw, &["status", "redemptionStatus"])
            .trim()
            .to_ascii_uppercase();
        let status = if raw_status.contains("CANCEL") || raw_status.contains("REFUND") {
            "CANCELED"
        } else {
            "FULFILLED"
        };
        base.kind = "redemption_status".to_string();
        base.platform = "twitch".to_string();
        base.redemption_status = status.to_string();
        base.reward_id = normalize_template(&raw_string(&sa.raw, &["rewardId"]));
        base.redemption_id = normalize_template(&raw_string(&sa.raw, &["redemptionId"]));
        rep.target_kind = "redemption_status".to_string();
        rep.status = SupportStatus::Supported;
        return (Some(base), rep, Vec::new());
    }

    // WebSocket Broadcast / Custom Event
    if matches_any_sub_type(
        &src_type,
        &[
            "core.websocket.broadcast",
            "websocketbroadcast",
            "websocket.broadcast",
            "customevent",
        ],
    ) {
        base.kind = "overlay_broadcast".to_string();
        let ev_name = raw_string(&sa.raw, &["eventName", "event", "name"]);
        base.event_name = if ev_name.is_empty() {
            "streamerbot_broadcast".to_string()
        } else {
            ev_name
        };
        base.payload = normalize_template(&raw_string(
            &sa.raw,
            &["data", "payload", "json", "message"],
        ));
        rep.target_kind = "overlay_broadcast".to_string();
        rep.status = SupportStatus::Supported;
        return (Some(base), rep, Vec::new());
    }

    // Unsupported fallback
    rep.status = SupportStatus::Unsupported;
    let type_label = {
        let s = sa.kind.as_string();
        if s.is_empty() {
            "unknown".to_string()
        } else {
            s
        }
    };
    rep.note = format!("{src_name} ({type_label}): no native TownCrier equivalent");
    (None, rep, Vec::new())
}

fn map_set_var_sub_action(
    mut base: BotSubActionDef,
    mut rep: SubActionReport,
    src_type: &str,
    src_name: &str,
    raw: &Map<String, Value>,
    is_numeric_global_set: bool,
) -> (BotSubActionDef, SubActionReport) {
    let dest = raw_int(raw, &["destination"]);
    let scope = if src_type.contains("userglobal")
        || src_type.contains("user")
        || (is_numeric_global_set && dest == Some(1))
    {
        "user_persistent"
    } else if is_numeric_global_set || src_type.contains("global") {
        if raw_bool(raw, &["persisted", "persistent"]) == Some(false) {
            "global_ephemeral"
        } else {
            "global_persistent"
        }
    } else {
        "arg"
    };
    let key = normalize_template(&raw_string(
        raw,
        &["variableName", "name", "key", "varName"],
    ));
    let val = normalize_template(&raw_string(raw, &["value", "val"]));
    let del = raw_bool(raw, &["delete", "unset"]).unwrap_or(false);

    base.kind = "set_var".to_string();
    base.scope = scope.to_string();
    base.key = key.clone();
    base.value = val;
    base.delete = del;
    rep.target_kind = "set_var".to_string();
    if key.is_empty() {
        rep.status = SupportStatus::Partial;
        rep.note = format!("{src_name}: missing variable name");
    } else {
        rep.status = SupportStatus::Supported;
    }
    (base, rep)
}

fn friendly_sb_step_name(sa: &SBSubAction, norm_type: &str) -> String {
    let t = sa.kind.has_int.then_some(sa.kind.int);
    match t {
        Some(1) => return "Play Sound".to_string(),
        Some(3) => return "File I/O: Write to File".to_string(),
        Some(4) => return "Run Action".to_string(),
        Some(5) => return "File I/O: Read Random Line".to_string(),
        Some(6) => return "Run a Program".to_string(),
        Some(8) => return "Set Timer State".to_string(),
        Some(9) => return "Set Command State".to_string(),
        Some(10) => return "Twitch: Send Message".to_string(),
        Some(12) => return "Twitch: Subscriber-Only Mode".to_string(),
        Some(13) => return "Twitch: Emote-Only Mode".to_string(),
        Some(14) => return "Twitch: Slow Mode".to_string(),
        Some(16) => return "Twitch: Set Channel Game".to_string(),
        Some(17) => return "Twitch: Create Stream Marker".to_string(),
        Some(19) => return "Twitch: Run Commercial".to_string(),
        Some(20) => return "Twitch: Timeout User".to_string(),
        Some(21) => return "Twitch: Get Broadcaster Info".to_string(),
        Some(22) => return "Twitch: Add Random Users".to_string(),
        Some(23) => return "Twitch: Send Announcement".to_string(),
        Some(24) => return "Twitch: Add Viewer Count".to_string(),
        Some(28) => return "Twitch: Follower-Only Mode".to_string(),
        Some(29) => return "Twitch: Send Shoutout".to_string(),
        Some(30) => return "OBS: Set Source Visibility".to_string(),
        Some(33) => return "OBS: Set Streaming State".to_string(),
        Some(34) => return "OBS: Set Active Scene".to_string(),
        Some(38) => return "OBS: Set Browser Source URL".to_string(),
        Some(39) => return "OBS: Set GDI Text".to_string(),
        Some(43) => return "OBS: Get Current Scene".to_string(),
        Some(46) => return "OBS: Raw Request".to_string(),
        Some(50) => return "Twitch: Add Target Info".to_string(),
        Some(51) => return "Twitch: Get Follow Age".to_string(),
        Some(52) => return "Twitch: Get Team Info for Target".to_string(),
        Some(120) => return format_if_else_name(&sa.raw),
        Some(121) => {
            return format_var_name(
                "Get Global Variable",
                &sa.raw,
                &[
                    "variableName",
                    "globalName",
                    "sourceVariable",
                    "name",
                    "key",
                ],
            )
        }
        Some(122) => {
            return format_var_name(
                "Set Global Variable",
                &sa.raw,
                &["variableName", "name", "key", "varName"],
            )
        }
        Some(123) => {
            return format_var_name(
                "Set Argument",
                &sa.raw,
                &["variableName", "name", "key", "varName"],
            )
        }
        Some(124) => return "Break".to_string(),
        Some(128) => return format_while_name(&sa.raw),
        Some(211) => return "Twitch: Reward Group Set Enabled".to_string(),
        Some(500) => return "Twitch: Start Raid".to_string(),
        Some(506) => return "Twitch: Get Follower Count".to_string(),
        Some(550) => return "Twitch: Add Present User".to_string(),
        Some(553) => return "Add User to Group".to_string(),
        Some(558) => return "User in Group".to_string(),
        Some(560) => return "Twitch: Reply to Message".to_string(),
        Some(601) => return "Speaker.bot: Speak".to_string(),
        Some(1000) => return "Quotes: Get Quote".to_string(),
        Some(1002) => return "Delay".to_string(),
        Some(1004) => return "Set Action State".to_string(),
        Some(1006) => return "File I/O: Read Lines from File".to_string(),
        Some(1007) => return "Network: Fetch URL".to_string(),
        Some(1009) => return format_comment_name(&sa.raw),
        Some(1013) => return "Commands: Get Commands".to_string(),
        Some(1020) => return "System Log".to_string(),
        Some(1021) => return "File I/O: Read Specific Line".to_string(),
        Some(1023) => return "Input Dialog".to_string(),
        Some(1024) => return format_toast_name(&sa.raw),
        Some(1036) => return "Quotes: Delete Quote".to_string(),
        Some(1037) => return "Quotes: Add Quote".to_string(),
        Some(1039) => return "File Exists".to_string(),
        Some(1040) => return "Folder Exists".to_string(),
        Some(7001) => return "Discord: Basic Webhook".to_string(),
        Some(11001) => return "Stream Deck: Set Title".to_string(),
        Some(11002) => return "Stream Deck: Set Background Color".to_string(),
        Some(11008) => return "Stream Deck: Set Value".to_string(),
        _ => {}
    }

    if matches_any_sub_type(
        norm_type,
        &["core.sounds.playsound", "playsound", "sound.play"],
    ) {
        "Play Sound".to_string()
    } else if matches_any_sub_type(
        norm_type,
        &[
            "core.fileio.readrandomlinefromfile",
            "readrandomlinefromfile",
            "readrandomline",
        ],
    ) {
        "File I/O: Read Random Line".to_string()
    } else if matches_any_sub_type(
        norm_type,
        &["core.system.runaprogram", "runaprogram", "runprogram"],
    ) {
        "Run a Program".to_string()
    } else if matches_any_sub_type(
        norm_type,
        &[
            "core.commands.setcommandstate",
            "setcommandstate",
            "enablecommand",
            "disablecommand",
        ],
    ) {
        "Set Command State".to_string()
    } else if matches_any_sub_type(norm_type, &["twitch.chat.sendmessage"]) {
        "Twitch: Send Message".to_string()
    } else if matches_any_sub_type(norm_type, &["twitch.chat.subonly"]) {
        "Twitch: Subscriber-Only Mode".to_string()
    } else if matches_any_sub_type(norm_type, &["twitch.chat.emoteonly"]) {
        "Twitch: Emote-Only Mode".to_string()
    } else if matches_any_sub_type(norm_type, &["twitch.chat.slowmode"]) {
        "Twitch: Slow Mode".to_string()
    } else if matches_any_sub_type(
        norm_type,
        &["twitch.channel.setgame", "twitch.channel.setcategory"],
    ) {
        "Twitch: Set Channel Game".to_string()
    } else if matches_any_sub_type(norm_type, &["twitch.channel.createstreammarker"]) {
        "Twitch: Create Stream Marker".to_string()
    } else if matches_any_sub_type(
        norm_type,
        &["twitch.channel.runcommercial", "runcommercial"],
    ) {
        "Twitch: Run Commercial".to_string()
    } else if matches_any_sub_type(norm_type, &["twitch.moderation.timeoutuser"]) {
        "Twitch: Timeout User".to_string()
    } else if matches_any_sub_type(norm_type, &["twitch.user.addrandomusers"]) {
        "Twitch: Add Random Users".to_string()
    } else if matches_any_sub_type(norm_type, &["twitch.chat.sendannouncement"]) {
        "Twitch: Send Announcement".to_string()
    } else if matches_any_sub_type(norm_type, &["twitch.channel.addviewercount"]) {
        "Twitch: Add Viewer Count".to_string()
    } else if matches_any_sub_type(norm_type, &["twitch.chat.followeronly"]) {
        "Twitch: Follower-Only Mode".to_string()
    } else if matches_any_sub_type(norm_type, &["twitch.user.sendshoutout"]) {
        "Twitch: Send Shoutout".to_string()
    } else if matches_any_sub_type(
        norm_type,
        &[
            "core.fileio.writetofile",
            "writetofile",
            "core.fileio.appendtofile",
            "appendtofile",
        ],
    ) {
        "File I/O: Write to File".to_string()
    } else if matches_any_sub_type(norm_type, &["core.actions.runaction", "runaction"]) {
        "Run Action".to_string()
    } else if matches_any_sub_type(norm_type, &["core.timers.settimerstate", "settimerstate"]) {
        "Set Timer State".to_string()
    } else if matches_any_sub_type(norm_type, &["twitch.user.getteaminfo"]) {
        "Twitch: Get Team Info for Target".to_string()
    } else if matches_any_sub_type(
        norm_type,
        &["twitch.rewards.groupsetenabled", "rewardgroupsetenabled"],
    ) {
        "Twitch: Reward Group Set Enabled".to_string()
    } else if matches_any_sub_type(norm_type, &["twitch.channel.startraid", "startraid"]) {
        "Twitch: Start Raid".to_string()
    } else if matches_any_sub_type(norm_type, &["twitch.channel.getfollowercount"]) {
        "Twitch: Get Follower Count".to_string()
    } else if matches_any_sub_type(norm_type, &["twitch.user.addpresentuser"]) {
        "Twitch: Add Present User".to_string()
    } else if matches_any_sub_type(norm_type, &["core.groups.addusertogroup", "addusertogroup"]) {
        "Add User to Group".to_string()
    } else if matches_any_sub_type(norm_type, &["core.groups.useringroup", "useringroup"]) {
        "User in Group".to_string()
    } else if matches_any_sub_type(norm_type, &["twitch.chat.replytomessage", "replytomessage"]) {
        "Twitch: Reply to Message".to_string()
    } else if matches_any_sub_type(norm_type, &["speakerbot.speak"]) {
        "Speaker.bot: Speak".to_string()
    } else if matches_any_sub_type(norm_type, &["core.quotes.getquote", "getquote"]) {
        "Quotes: Get Quote".to_string()
    } else if matches_any_sub_type(
        norm_type,
        &[
            "core.actions.setactionstate",
            "setactionstate",
            "enableaction",
            "disableaction",
        ],
    ) {
        "Set Action State".to_string()
    } else if matches_any_sub_type(
        norm_type,
        &["core.fileio.readlinesfromfile", "readlinesfromfile"],
    ) {
        "File I/O: Read Lines from File".to_string()
    } else if matches_any_sub_type(norm_type, &["core.network.fetchurl", "fetchurl"]) {
        "Network: Fetch URL".to_string()
    } else if matches_any_sub_type(norm_type, &["core.commands.getcommands", "getcommands"]) {
        "Commands: Get Commands".to_string()
    } else if matches_any_sub_type(
        norm_type,
        &[
            "core.fileio.readspecificlinefromfile",
            "readspecificlinefromfile",
        ],
    ) {
        "File I/O: Read Specific Line".to_string()
    } else if matches_any_sub_type(norm_type, &["core.system.inputdialog", "inputdialog"]) {
        "Input Dialog".to_string()
    } else if matches_any_sub_type(norm_type, &["core.quotes.deletequote", "deletequote"]) {
        "Quotes: Delete Quote".to_string()
    } else if matches_any_sub_type(norm_type, &["core.quotes.addquote", "addquote"]) {
        "Quotes: Add Quote".to_string()
    } else if matches_any_sub_type(norm_type, &["streamdeck.settitle"]) {
        "Stream Deck: Set Title".to_string()
    } else if matches_any_sub_type(norm_type, &["streamdeck.setbackgroundcolor"]) {
        "Stream Deck: Set Background Color".to_string()
    } else if matches_any_sub_type(norm_type, &["streamdeck.setvalue"]) {
        "Stream Deck: Set Value".to_string()
    } else if matches_any_sub_type(
        norm_type,
        &["core.globals.globalget", "globalget", "getglobal"],
    ) {
        format_var_name(
            "Get Global Variable",
            &sa.raw,
            &[
                "variableName",
                "globalName",
                "sourceVariable",
                "name",
                "key",
            ],
        )
    } else if matches_any_sub_type(norm_type, &["core.logic.while", "while", "logic.while"]) {
        format_while_name(&sa.raw)
    } else if matches_any_sub_type(norm_type, &["core.delay", "delay", "wait"]) {
        "Delay".to_string()
    } else if matches_any_sub_type(norm_type, &["core.system.log", "core.log", "log"]) {
        "System Log".to_string()
    } else if matches_any_sub_type(
        norm_type,
        &[
            "core.system.toastnotification",
            "toastnotification",
            "toast",
        ],
    ) {
        format_toast_name(&sa.raw)
    } else if matches_any_sub_type(norm_type, &["core.fileio.fileexists", "fileexists"]) {
        "File Exists".to_string()
    } else if matches_any_sub_type(norm_type, &["core.fileio.folderexists", "folderexists"]) {
        "Folder Exists".to_string()
    } else if matches_any_sub_type(
        norm_type,
        &[
            "discord.basicwebhook",
            "discord.sendwebhook",
            "discordwebhook",
        ],
    ) {
        "Discord: Basic Webhook".to_string()
    } else if matches_any_sub_type(norm_type, &["core.logic.comment", "comment"]) {
        format_comment_name(&sa.raw)
    } else if matches_any_sub_type(
        norm_type,
        &[
            "twitch.user.addbroadcasterinfo",
            "addbroadcasterinfo",
            "getbroadcasterinfo",
        ],
    ) {
        "Twitch: Get Broadcaster Info".to_string()
    } else if matches_any_sub_type(
        norm_type,
        &["twitch.user.addtargetinfo", "addtargetinfo", "getuserinfo"],
    ) {
        "Twitch: Add Target Info".to_string()
    } else if matches_any_sub_type(
        norm_type,
        &[
            "twitch.user.getfollowage",
            "twitch.user.getfollowageinfo",
            "getfollowage",
            "getfollowageinfo",
            "followage",
        ],
    ) {
        "Twitch: Get Follow Age".to_string()
    } else if matches_any_sub_type(
        norm_type,
        &["core.globals.globalset", "globalset", "setglobal"],
    ) {
        format_var_name(
            "Set Global Variable",
            &sa.raw,
            &["variableName", "name", "key", "varName"],
        )
    } else if matches_any_sub_type(norm_type, &["core.arguments.setargument", "setargument"]) {
        format_var_name(
            "Set Argument",
            &sa.raw,
            &["variableName", "name", "key", "varName"],
        )
    } else if matches_any_sub_type(norm_type, &["core.logic.break", "break", "logic.break"]) {
        "Break".to_string()
    } else if matches_any_sub_type(
        norm_type,
        &["core.logic.ifelse", "ifelse", "logic.ifelse", "logicifelse"],
    ) {
        format_if_else_name(&sa.raw)
    } else if is_csharp_method_sub_action(norm_type, sa) {
        let m = raw_string(&sa.raw, &["method", "methodName"]);
        if m.trim().is_empty() {
            "Execute C# Method".to_string()
        } else {
            format!("Execute C# Method ({})", m.trim())
        }
    } else if is_csharp_sub_action(norm_type, sa) {
        "Execute C# Code".to_string()
    } else {
        String::new()
    }
}

fn format_var_name(label: &str, raw: &Map<String, Value>, keys: &[&str]) -> String {
    let k = raw_string(raw, keys);
    let trimmed = k.trim();
    if trimmed.is_empty() {
        label.to_string()
    } else {
        format!("{label} ({trimmed})")
    }
}

fn format_toast_name(raw: &Map<String, Value>) -> String {
    let t = raw_string(raw, &["title"]);
    let trimmed = t.trim();
    if trimmed.is_empty() {
        "Toast Notification".to_string()
    } else {
        format!("Toast Notification ({trimmed})")
    }
}

fn format_comment_name(raw: &Map<String, Value>) -> String {
    let text = raw_string(raw, &["comment", "text", "value", "message"]);
    let preview = text.split_whitespace().collect::<Vec<_>>().join(" ");
    if preview.is_empty() {
        return "Comment".to_string();
    }
    let truncated = if preview.chars().count() > 60 {
        format!("{}…", preview.chars().take(60).collect::<String>())
    } else {
        preview
    };
    format!("Comment ({truncated})")
}

fn format_if_else_name(raw: &Map<String, Value>) -> String {
    let lhs = normalize_template(&raw_string(
        raw,
        &["input", "lhs", "variableName", "variable", "left"],
    ));
    let rhs = normalize_template(&raw_string(raw, &["value", "rhs", "compareValue", "right"]));
    let op = map_sb_operator(&raw_string(raw, &["operation", "operator", "condition"]));
    if !lhs.is_empty() || !rhs.is_empty() {
        format!("If / Else ({lhs} {op} {rhs})")
    } else {
        "If / Else".to_string()
    }
}

fn format_while_name(raw: &Map<String, Value>) -> String {
    let lhs = normalize_template(&raw_string(
        raw,
        &["input", "lhs", "variableName", "variable", "left"],
    ));
    let rhs = normalize_template(&raw_string(raw, &["value", "rhs", "compareValue", "right"]));
    let op = map_sb_while_operator(&raw_string(raw, &["operation", "operator", "condition"]));
    if !lhs.is_empty() || !rhs.is_empty() {
        format!("While ({lhs} {op} {rhs})")
    } else {
        "While".to_string()
    }
}

fn map_if_else_sub_action(
    mut base: BotSubActionDef,
    mut rep: SubActionReport,
    act_id: &str,
    act_name: &str,
    sa: &SBSubAction,
    opts: &MapOptions,
) -> (
    Option<BotSubActionDef>,
    SubActionReport,
    Vec<ImportedCSharpScript>,
) {
    let mut lhs = normalize_template(&raw_string(
        &sa.raw,
        &["input", "lhs", "variableName", "variable", "left"],
    ));
    if !lhs.is_empty() && !lhs.contains('%') {
        lhs = format!("%{lhs}%");
    }
    let mut rhs = normalize_template(&raw_string(
        &sa.raw,
        &["value", "rhs", "compareValue", "right"],
    ));
    let raw_op = raw_string(&sa.raw, &["operation", "operator", "condition"])
        .trim()
        .to_ascii_lowercase();
    let op = map_sb_operator(&raw_op);
    if op == "regex" || op == "not_regex" {
        rhs = rhs.replace("(?I)", "(?i)");
    }
    let ci = if raw_op == "7" || raw_op == "8" {
        true
    } else if let Some(cs) = raw_bool(&sa.raw, &["caseSensitive"]) {
        !cs
    } else {
        raw_bool(&sa.raw, &["ignoreCase"]).unwrap_or(true)
    };

    base.kind = "if_else".to_string();
    base.lhs = lhs;
    base.operator = op.to_string();
    base.rhs = rhs;
    base.case_insensitive = Some(ci);

    let mut child_notes = Vec::new();
    let mut nested_cs = Vec::new();
    let mut worst = SupportStatus::Supported;
    let mut unsupported_children = 0usize;

    let has_branch_containers = sa
        .sub_actions
        .iter()
        .any(|c| c.kind.has_int && matches!(c.kind.int, 99901 | 99902));

    let mut apply_branch = |children: &[SBSubAction], prefix: &str| -> Vec<BotSubActionDef> {
        let mut branch_idx = 0usize;
        let (c_mapped, c_reps, c_scripts, c_notes) =
            flatten_and_map_sub_actions(children, act_id, act_name, prefix, opts, &mut branch_idx);
        nested_cs.extend(c_scripts);
        for cr in &c_reps {
            if cr.status != SupportStatus::Supported {
                worst = SupportStatus::Partial;
            }
            if cr.status == SupportStatus::Unsupported {
                unsupported_children += 1;
            }
            unsupported_children += cr.unsupported_children;
        }
        child_notes.extend(c_notes);
        c_mapped
    };

    if has_branch_containers {
        for child in &sa.sub_actions {
            if child.kind.has_int && child.kind.int == 99901 {
                base.then_sub_actions
                    .extend(apply_branch(&child.sub_actions, "Then"));
            } else if child.kind.has_int && child.kind.int == 99902 {
                base.else_sub_actions
                    .extend(apply_branch(&child.sub_actions, "Else"));
            } else {
                base.then_sub_actions
                    .extend(apply_branch(std::slice::from_ref(child), "Then"));
            }
        }
    } else if !sa.sub_actions.is_empty() {
        base.then_sub_actions
            .extend(apply_branch(&sa.sub_actions, ""));
    }

    let true_act = raw_string(&sa.raw, &["trueActionId", "doActionId", "actionId"]);
    if is_valid_sb_action_ref(&true_act) {
        base.then_sub_actions.push(BotSubActionDef {
            id: format!("{}-then-run", base.id),
            kind: "run_action".to_string(),
            enabled: true,
            target_action_id: true_act.trim().to_string(),
            ..Default::default()
        });
    }
    if raw_int(&sa.raw, &["afterAction"]) == Some(0) {
        base.then_sub_actions.push(BotSubActionDef {
            id: format!("{}-then-break", base.id),
            kind: "break".to_string(),
            enabled: true,
            ..Default::default()
        });
    }
    let false_act = raw_string(&sa.raw, &["falseActionId", "elseActionId"]);
    if is_valid_sb_action_ref(&false_act) {
        base.else_sub_actions.push(BotSubActionDef {
            id: format!("{}-else-run", base.id),
            kind: "run_action".to_string(),
            enabled: true,
            target_action_id: false_act.trim().to_string(),
            ..Default::default()
        });
    }
    if raw_int(&sa.raw, &["falseAfterAction"]) == Some(0) {
        base.else_sub_actions.push(BotSubActionDef {
            id: format!("{}-else-break", base.id),
            kind: "break".to_string(),
            enabled: true,
            ..Default::default()
        });
    }

    rep.target_kind = "if_else".to_string();
    rep.status = worst;
    rep.unsupported_children = unsupported_children;
    if !child_notes.is_empty() {
        rep.note = child_notes.join("; ");
    }
    (Some(base), rep, nested_cs)
}

fn map_while_sub_action(
    mut base: BotSubActionDef,
    mut rep: SubActionReport,
    act_id: &str,
    act_name: &str,
    sa: &SBSubAction,
    opts: &MapOptions,
) -> (
    Option<BotSubActionDef>,
    SubActionReport,
    Vec<ImportedCSharpScript>,
) {
    let mut lhs = normalize_template(&raw_string(
        &sa.raw,
        &["input", "lhs", "variableName", "variable", "left"],
    ));
    if !lhs.is_empty() && !lhs.contains('%') {
        lhs = format!("%{lhs}%");
    }
    let mut rhs = normalize_template(&raw_string(
        &sa.raw,
        &["value", "rhs", "compareValue", "right"],
    ));
    let raw_op = raw_string(&sa.raw, &["operation", "operator", "condition"])
        .trim()
        .to_ascii_lowercase();
    let op = map_sb_while_operator(&raw_op);
    if op == "regex" || op == "not_regex" {
        rhs = rhs.replace("(?I)", "(?i)");
    }
    let ci = if raw_op == "7" || raw_op == "8" {
        true
    } else if let Some(cs) = raw_bool(&sa.raw, &["caseSensitive"]) {
        !cs
    } else {
        raw_bool(&sa.raw, &["ignoreCase"]).unwrap_or(true)
    };

    base.kind = "while".to_string();
    base.lhs = lhs;
    base.operator = op.to_string();
    base.rhs = rhs;
    base.case_insensitive = Some(ci);

    let mut branch_idx = 0usize;
    let (c_mapped, c_reps, c_scripts, c_notes) = flatten_and_map_sub_actions(
        &sa.sub_actions,
        act_id,
        act_name,
        "While",
        opts,
        &mut branch_idx,
    );
    base.sub_actions = c_mapped;

    let mut worst = SupportStatus::Supported;
    let mut unsupported_children = 0usize;
    for cr in &c_reps {
        if cr.status != SupportStatus::Supported {
            worst = SupportStatus::Partial;
        }
        if cr.status == SupportStatus::Unsupported {
            unsupported_children += 1;
        }
        unsupported_children += cr.unsupported_children;
    }

    rep.target_kind = "while".to_string();
    rep.status = worst;
    rep.unsupported_children = unsupported_children;
    if !c_notes.is_empty() {
        rep.note = c_notes.join("; ");
    }
    (Some(base), rep, c_scripts)
}

pub(crate) fn map_sb_operator(raw: &str) -> &'static str {
    match raw.trim().to_ascii_lowercase().as_str() {
        "1" | "neq" | "notequals" | "not_equals" | "!=" => "neq",
        "2" | "contains" => "contains",
        "3" | "regex" | "regexmatch" | "matches_regex" => "regex",
        "notregex" | "not_regex" | "does_not_match_regex" => "not_regex",
        "gt" | "greaterthan" | ">" | "5" => "gt",
        "gte" | "greaterthanorequal" | ">=" => "gte",
        "lt" | "lessthan" | "<" | "4" => "lt",
        "lte" | "lessthanorequal" | "<=" => "lte",
        "6" | "9" | "empty" | "isempty" => "empty",
        "7" => "eq",
        "8" => "neq",
        "notempty" | "not_empty" | "isnotempty" => "not_empty",
        _ => "eq",
    }
}

pub(crate) fn map_sb_while_operator(raw: &str) -> &'static str {
    match raw.trim().to_ascii_lowercase().as_str() {
        "4" => "gt",
        "5" => "lt",
        _ => map_sb_operator(raw),
    }
}

fn map_sb_announcement_color(raw: &Map<String, Value>) -> String {
    if let Some(n) = raw_int(raw, &["color"]) {
        return match n {
            1 => "blue",
            2 => "green",
            3 => "orange",
            4 => "purple",
            _ => "primary",
        }
        .to_string();
    }
    raw_string(raw, &["color"]).trim().to_ascii_lowercase()
}

fn contains_dollar_math(s: &str) -> bool {
    s.to_ascii_lowercase().contains("$math(")
}

fn map_obs_sub_action(
    mut base: BotSubActionDef,
    mut rep: SubActionReport,
    src_type: &str,
    src_name: &str,
    sa: &SBSubAction,
    raw: &Map<String, Value>,
) -> (Option<BotSubActionDef>, SubActionReport) {
    base.kind = "obs".to_string();
    rep.target_kind = "obs".to_string();
    let scene = normalize_template(&raw_string(raw, &["sceneName", "scene"]));
    let source = normalize_template(&raw_string(raw, &["sourceName", "source"]));
    let filter = normalize_template(&raw_string(raw, &["filterName", "filter"]));
    let input = normalize_template(&raw_string(
        raw,
        &["inputName", "input", "sourceName", "source"],
    ));
    let t_int = sa.kind.has_int.then_some(sa.kind.int);

    if t_int == Some(30) {
        base.obs_operation = "set_source_visible".to_string();
        base.obs_scene = scene;
        base.obs_source = source;
        let (mode, vis) = resolve_sb_numeric_obs_visibility(raw);
        base.obs_mode = mode;
        base.obs_visible = vis;
        rep.status = SupportStatus::Supported;
        (Some(base), rep)
    } else if t_int == Some(33) {
        base.obs_operation = "toggle_stream".to_string();
        base.obs_mode = match raw_int(raw, &["state"]) {
            Some(0) => "stop",
            Some(1) => "start",
            _ => "toggle",
        }
        .to_string();
        rep.status = SupportStatus::Supported;
        (Some(base), rep)
    } else if t_int == Some(34) {
        base.obs_operation = "set_scene".to_string();
        base.obs_scene = scene;
        rep.status = SupportStatus::Supported;
        (Some(base), rep)
    } else if t_int == Some(39) {
        base.obs_operation = "set_text".to_string();
        base.obs_scene = scene;
        base.obs_source = source;
        base.obs_input = input;
        base.text = normalize_template(&raw_string(raw, &["text", "message"]));
        rep.status = SupportStatus::Supported;
        (Some(base), rep)
    } else if t_int == Some(43) {
        base.obs_operation = "get_current_scene".to_string();
        rep.status = SupportStatus::Supported;
        (Some(base), rep)
    } else if t_int == Some(46) {
        base.obs_operation = "custom_request".to_string();
        let (req_type, req_data) = parse_sb_obs_raw_payload(raw);
        base.obs_request_type = req_type;
        base.obs_request_data = normalize_template(&req_data);
        base.prefix = raw_string(raw, &["prefix"]);
        if let Some(rta) = raw_bool(raw, &["resultsToArgs"]) {
            base.parse_json = rta;
        }
        rep.status = SupportStatus::Supported;
        (Some(base), rep)
    } else if t_int == Some(38) {
        base.obs_operation = "custom_request".to_string();
        base.obs_request_type = "SetInputSettings".to_string();
        let req_url = normalize_template(&raw_string(raw, &["url", "browserUrl", "text", "value"]));
        base.obs_request_data = json!({
            "inputName": input,
            "inputSettings": { "url": req_url }
        })
        .to_string();
        rep.status = SupportStatus::Supported;
        (Some(base), rep)
    } else if src_type.contains("setpreviewscene") || src_type.contains("previewscene") {
        base.obs_operation = "set_scene".to_string();
        base.obs_scene = scene;
        base.obs_mode = "preview".to_string();
        rep.status = SupportStatus::Supported;
        (Some(base), rep)
    } else if src_type.contains("setactivescene") || src_type.contains("setscene") {
        base.obs_operation = "set_scene".to_string();
        base.obs_scene = scene;
        rep.status = SupportStatus::Supported;
        (Some(base), rep)
    } else if src_type.contains("previousscene") {
        base.obs_operation = "previous_scene".to_string();
        rep.status = SupportStatus::Supported;
        (Some(base), rep)
    } else if src_type.contains("sourcevisibility") || src_type.contains("sceneitemenabled") {
        base.obs_operation = "set_source_visible".to_string();
        base.obs_scene = scene;
        base.obs_source = source;
        let (mode, vis) =
            resolve_obs_tri_state_mode(raw, "state", "visible", "show", "hide", "toggle");
        base.obs_mode = mode;
        base.obs_visible = vis;
        rep.status = SupportStatus::Supported;
        (Some(base), rep)
    } else if src_type.contains("filter") {
        base.obs_operation = "set_filter_enabled".to_string();
        base.obs_scene = scene;
        base.obs_source = source;
        base.obs_filter = filter;
        let (mode, en) =
            resolve_obs_tri_state_mode(raw, "state", "enabled", "enable", "disable", "toggle");
        base.obs_mode = if mode.is_empty() {
            if en { "enable" } else { "disable" }.to_string()
        } else {
            mode
        };
        rep.status = SupportStatus::Supported;
        (Some(base), rep)
    } else if src_type.contains("mute") {
        base.obs_operation = "set_mute".to_string();
        base.obs_input = input;
        let (mode, muted) =
            resolve_obs_tri_state_mode(raw, "state", "muted", "mute", "unmute", "toggle");
        base.obs_mode = mode;
        base.obs_muted = muted;
        rep.status = SupportStatus::Supported;
        (Some(base), rep)
    } else if src_type.contains("volume") {
        base.obs_operation = "set_volume".to_string();
        base.obs_input = input;
        if let Some(v) = raw_float(raw, &["volume", "volumePct", "percent"]) {
            base.obs_volume_pct = v;
        }
        rep.status = SupportStatus::Supported;
        (Some(base), rep)
    } else if src_type.contains("gditext")
        || src_type.contains("freetypetext")
        || src_type.contains("settext")
    {
        base.obs_operation = "set_text".to_string();
        base.obs_input = input;
        base.text = normalize_template(&raw_string(raw, &["text", "message"]));
        rep.status = SupportStatus::Supported;
        (Some(base), rep)
    } else if src_type.contains("setbrowsersourceurl") || src_type.contains("browserurl") {
        base.obs_operation = "custom_request".to_string();
        base.obs_request_type = "SetInputSettings".to_string();
        let req_url = normalize_template(&raw_string(raw, &["url", "browserUrl", "text", "value"]));
        base.obs_request_data = json!({
            "inputName": input,
            "inputSettings": { "url": req_url }
        })
        .to_string();
        rep.status = SupportStatus::Supported;
        (Some(base), rep)
    } else if src_type.contains("settransition") || src_type.contains("setcurrentscenetransition") {
        base.obs_operation = "set_transition".to_string();
        base.obs_transition =
            normalize_template(&raw_string(raw, &["transitionName", "transition", "name"]));
        if let Some(dur) = raw_int(raw, &["duration", "transitionDuration", "durationMs"]) {
            if dur > 0 {
                base.obs_duration_ms = dur as i32;
            }
        }
        rep.status = SupportStatus::Supported;
        (Some(base), rep)
    } else if src_type.contains("studiomode") {
        base.obs_operation = "studio_mode".to_string();
        if src_type.contains("transition")
            || raw_string(raw, &["action", "mode"]).contains("transition")
        {
            base.obs_mode = "transition".to_string();
        } else {
            let (mode, _) =
                resolve_obs_tri_state_mode(raw, "state", "enabled", "enable", "disable", "toggle");
            base.obs_mode = mode;
        }
        rep.status = SupportStatus::Supported;
        (Some(base), rep)
    } else if src_type.contains("resettransform") {
        base.obs_operation = "reset_transform".to_string();
        base.obs_scene = scene;
        base.obs_source = source;
        rep.status = SupportStatus::Supported;
        (Some(base), rep)
    } else if src_type.contains("setsourceposition")
        || src_type.contains("setsourcescale")
        || src_type.contains("setsourcerotation")
        || src_type.contains("settransform")
    {
        base.obs_operation = "set_transform".to_string();
        base.obs_scene = scene;
        base.obs_source = source;
        base.obs_transform = Some(BotOBSTransform {
            position_x: raw_float(raw, &["positionX", "x"]),
            position_y: raw_float(raw, &["positionY", "y"]),
            scale_x: raw_float(raw, &["scaleX"]),
            scale_y: raw_float(raw, &["scaleY"]),
            rotation: raw_float(raw, &["rotation", "angle"]),
            ..Default::default()
        });
        rep.status = SupportStatus::Supported;
        (Some(base), rep)
    } else if src_type.contains("mediacontrol") {
        base.obs_operation = "media_action".to_string();
        base.obs_input = input;
        let m = raw_string(raw, &["action", "mediaAction", "state"]).to_ascii_lowercase();
        base.obs_mode = if m.contains("pause") {
            "pause"
        } else if m.contains("restart") {
            "restart"
        } else if m.contains("stop") {
            "stop"
        } else {
            "play"
        }
        .to_string();
        rep.status = SupportStatus::Supported;
        (Some(base), rep)
    } else if src_type.contains("refreshbrowser") {
        base.obs_operation = "refresh_browser".to_string();
        base.obs_input = input;
        rep.status = SupportStatus::Supported;
        (Some(base), rep)
    } else if src_type.contains("togglerecord") || src_type.contains("record") {
        base.obs_operation = "toggle_record".to_string();
        rep.status = SupportStatus::Supported;
        (Some(base), rep)
    } else if src_type.contains("togglestream") || src_type.contains("stream") {
        base.obs_operation = "toggle_stream".to_string();
        rep.status = SupportStatus::Supported;
        (Some(base), rep)
    } else if src_type.contains("replay") {
        base.obs_operation = "save_replay".to_string();
        rep.status = SupportStatus::Supported;
        (Some(base), rep)
    } else if src_type.contains("raw") || src_type.contains("custom") {
        base.obs_operation = "custom_request".to_string();
        base.obs_request_type = raw_string(raw, &["requestType", "request"]);
        base.obs_request_data =
            normalize_template(&raw_string(raw, &["requestData", "data", "payload"]));
        rep.status = SupportStatus::Supported;
        (Some(base), rep)
    } else {
        rep.target_kind.clear();
        rep.status = SupportStatus::Unsupported;
        rep.note = format!(
            "{src_name} ({}): unsupported OBS operation",
            rep.source_type
        );
        (None, rep)
    }
}

fn resolve_obs_tri_state_mode(
    raw: &Map<String, Value>,
    state_key: &str,
    bool_key: &str,
    on_word: &str,
    off_word: &str,
    toggle_word: &str,
) -> (String, bool) {
    let s = raw_string(raw, &[state_key, "mode"])
        .trim()
        .to_ascii_lowercase();
    if !s.is_empty() {
        if s == "0" || s == "false" || s == off_word {
            return (off_word.to_string(), false);
        }
        if s == "1" || s == "true" || s == on_word {
            return (on_word.to_string(), true);
        }
        if s == "2" || s == toggle_word {
            return (toggle_word.to_string(), false);
        }
    }
    if let Some(b) = raw_bool(raw, &[bool_key]) {
        return if b {
            (on_word.to_string(), true)
        } else {
            (off_word.to_string(), false)
        };
    }
    (toggle_word.to_string(), false)
}

fn resolve_sb_numeric_obs_visibility(raw: &Map<String, Value>) -> (String, bool) {
    if let Some(st_val) = raw_int(raw, &["state"]) {
        return match st_val {
            0 => ("show".to_string(), true),
            1 => ("hide".to_string(), false),
            _ => ("toggle".to_string(), false),
        };
    }
    resolve_obs_tri_state_mode(raw, "state", "visible", "show", "hide", "toggle")
}

fn map_moderate_sub_action(
    mut base: BotSubActionDef,
    mut rep: SubActionReport,
    src_type: &str,
    sa: &SBSubAction,
    raw: &Map<String, Value>,
) -> (BotSubActionDef, SubActionReport) {
    base.kind = "moderate".to_string();
    base.platform = detect_platform_from_type(src_type, raw);
    base.target = normalize_template(&raw_string(
        raw,
        &[
            "displayName",
            "userName",
            "specificId",
            "user",
            "target",
            "messageId",
        ],
    ));
    base.reason = normalize_template(&raw_string(raw, &["reason"]));
    if let Some(dur) = raw_int(raw, &["duration", "durationSeconds"]) {
        if dur > 0 {
            base.duration_seconds = dur as i32;
        }
    }
    if (sa.kind.has_int && sa.kind.int == 20) || src_type.contains("timeout") {
        base.operation = "timeout".to_string();
        if base.target.is_empty() && raw_int(raw, &["timeoutType"]) == Some(0) {
            base.target = "%user%".to_string();
        }
        if base.duration_seconds <= 0 {
            base.duration_seconds = 600;
        }
    } else if src_type.contains("unban") {
        base.operation = "unban".to_string();
    } else if src_type.contains("ban") {
        base.operation = "ban".to_string();
    } else {
        base.operation = "delete".to_string();
    }
    rep.target_kind = "moderate".to_string();
    rep.status = SupportStatus::Supported;
    (base, rep)
}

fn map_platform_action_sub_action(
    mut base: BotSubActionDef,
    mut rep: SubActionReport,
    src_type: &str,
    sa: &SBSubAction,
    raw: &Map<String, Value>,
) -> (BotSubActionDef, SubActionReport) {
    base.kind = "platform_action".to_string();
    base.platform = detect_platform_from_type(src_type, raw);
    let t_int = sa.kind.has_int.then_some(sa.kind.int);

    match t_int {
        Some(12) => {
            base.operation = "chat_mode".to_string();
            base.mode = if resolve_sb_numeric_chat_mode_on(raw) {
                "sub_on"
            } else {
                "sub_off"
            }
            .to_string();
        }
        Some(13) => {
            base.operation = "chat_mode".to_string();
            base.mode = if resolve_sb_numeric_chat_mode_on(raw) {
                "emote_on"
            } else {
                "emote_off"
            }
            .to_string();
        }
        Some(14) => {
            base.operation = "chat_mode".to_string();
            base.mode = if resolve_sb_numeric_chat_mode_on(raw) {
                "slow_on"
            } else {
                "slow_off"
            }
            .to_string();
            if let Some(dur) = raw_int(raw, &["duration", "delay", "seconds"]) {
                if dur > 0 {
                    base.duration_seconds = dur as i32;
                }
            }
        }
        Some(28) => {
            base.operation = "chat_mode".to_string();
            base.mode = if resolve_sb_numeric_chat_mode_on(raw) {
                "follower_on"
            } else {
                "follower_off"
            }
            .to_string();
            if let Some(dur) = raw_int(raw, &["duration", "minutes"]) {
                if dur > 0 {
                    base.duration_seconds = dur as i32;
                }
            }
        }
        Some(16) => {
            base.operation = "update_channel_info".to_string();
            base.channel_category =
                normalize_template(&raw_string(raw, &["game", "category", "gameName"]));
            if base.channel_category.is_empty() {
                let gid = raw_string(raw, &["gameId"]);
                if !gid.trim().is_empty() {
                    base.mode = "game_id".to_string();
                    base.channel_category = normalize_template(gid.trim());
                }
            }
        }
        Some(17) => {
            base.operation = "stream_marker".to_string();
            base.text = normalize_template(&raw_string(raw, &["description", "text", "message"]));
        }
        Some(19) => {
            base.operation = "commercial".to_string();
            if let Some(dur) = raw_int(raw, &["duration", "length", "seconds"]) {
                if dur > 0 {
                    base.duration_seconds = dur as i32;
                }
            }
        }
        Some(22) => {
            base.operation = "random_users".to_string();
            base.count = raw_int(raw, &["count"]).filter(|&c| c > 0).unwrap_or(1) as i32;
        }
        Some(24) => {
            base.operation = "viewer_count".to_string();
        }
        Some(29) => {
            base.operation = "shoutout".to_string();
            base.target = normalize_template(&raw_string(
                raw,
                &["userLogin", "userName", "targetUser", "user", "target"],
            ));
        }
        Some(52) => {
            base.operation = "team_info".to_string();
            base.target = normalize_template(&raw_string(
                raw,
                &["userLogin", "userName", "targetUser", "user", "target"],
            ));
        }
        Some(211) => {
            base.operation = "toggle_reward_group".to_string();
            base.target = normalize_template(&raw_string(raw, &["groupName", "group", "name"]));
            base.mode = resolve_sb_numeric_enable_state(raw);
        }
        Some(500) => {
            base.operation = "raid".to_string();
            base.mode = "start".to_string();
            base.target = normalize_template(&raw_string(
                raw,
                &["userLogin", "userName", "targetUser", "user", "target"],
            ));
        }
        Some(506) => {
            base.operation = "follower_count".to_string();
        }
        Some(550) => {
            base.operation = "present_user".to_string();
            if let Some(idx) = raw_int(raw, &["userIndex", "index", "count"]) {
                if idx >= 0 {
                    base.count = idx as i32;
                }
            }
        }
        _ => {
            map_platform_action_by_name(&mut base, src_type, raw);
        }
    }

    rep.target_kind = "platform_action".to_string();
    rep.status = SupportStatus::Supported;
    (base, rep)
}

fn map_platform_action_by_name(
    base: &mut BotSubActionDef,
    src_type: &str,
    raw: &Map<String, Value>,
) {
    if src_type.contains("addrandomusers") {
        base.operation = "random_users".to_string();
        base.count = raw_int(raw, &["count"]).filter(|&c| c > 0).unwrap_or(1) as i32;
    } else if src_type.contains("addpresentuser") {
        base.operation = "present_user".to_string();
        if let Some(idx) = raw_int(raw, &["userIndex", "index", "count"]) {
            if idx >= 0 {
                base.count = idx as i32;
            }
        }
    } else if src_type.contains("addviewercount") {
        base.operation = "viewer_count".to_string();
    } else if src_type.contains("getfollowercount") {
        base.operation = "follower_count".to_string();
    } else if src_type.contains("getteaminfo") {
        base.operation = "team_info".to_string();
        base.target = normalize_template(&raw_string(
            raw,
            &["userLogin", "userName", "targetUser", "user", "target"],
        ));
    } else if src_type.contains("rewardgroupsetenabled")
        || src_type.contains("rewards.groupsetenabled")
    {
        base.operation = "toggle_reward_group".to_string();
        base.target = normalize_template(&raw_string(raw, &["groupName", "group", "name"]));
        base.mode = resolve_sb_numeric_enable_state(raw);
    } else if src_type.contains("shoutout") {
        base.operation = "shoutout".to_string();
        base.target = normalize_template(&raw_string(
            raw,
            &["userName", "targetUser", "user", "target"],
        ));
    } else if src_type.contains("clip") {
        base.operation = "create_clip".to_string();
    } else if src_type.contains("marker") {
        base.operation = "stream_marker".to_string();
        base.text = normalize_template(&raw_string(raw, &["description", "text", "message"]));
    } else if src_type.contains("sendwhisper") {
        base.operation = "whisper".to_string();
        base.target = normalize_template(&raw_string(
            raw,
            &["userName", "targetUser", "user", "target"],
        ));
        base.text = normalize_template(&raw_string(raw, &["message", "text"]));
    } else if src_type.contains("warnuser") {
        base.operation = "warn_user".to_string();
        base.target = normalize_template(&raw_string(
            raw,
            &["userName", "targetUser", "user", "target"],
        ));
        base.reason = normalize_template(&raw_string(raw, &["reason", "message", "text"]));
    } else if src_type.contains("addvip") {
        base.operation = "add_vip".to_string();
        base.target = normalize_template(&raw_string(
            raw,
            &["userName", "targetUser", "user", "target"],
        ));
    } else if src_type.contains("removevip") {
        base.operation = "remove_vip".to_string();
        base.target = normalize_template(&raw_string(
            raw,
            &["userName", "targetUser", "user", "target"],
        ));
    } else if src_type.contains("addmoderator") {
        base.operation = "add_moderator".to_string();
        base.target = normalize_template(&raw_string(
            raw,
            &["userName", "targetUser", "user", "target"],
        ));
    } else if src_type.contains("removemoderator") {
        base.operation = "remove_moderator".to_string();
        base.target = normalize_template(&raw_string(
            raw,
            &["userName", "targetUser", "user", "target"],
        ));
    } else if src_type.contains("polls.create") {
        base.operation = "create_poll".to_string();
        base.text = normalize_template(&raw_string(raw, &["title", "question", "name"]));
        for ch in raw_string_slice(raw, &["choices", "options"]) {
            let nt = normalize_template(&ch);
            if !nt.is_empty() {
                base.channel_tags.push(nt);
            }
        }
        base.duration_seconds = raw_int(raw, &["duration", "durationSeconds"])
            .filter(|&d| d > 0)
            .unwrap_or(60) as i32;
    } else if src_type.contains("polls.terminate") || src_type.contains("polls.archive") {
        base.operation = "end_poll".to_string();
        base.target = normalize_template(&raw_string(raw, &["pollId", "id"]));
        base.mode = if src_type.contains("archive") {
            "ARCHIVED"
        } else {
            "TERMINATED"
        }
        .to_string();
    } else if src_type.contains("predictions.create") {
        base.operation = "create_prediction".to_string();
        base.text = normalize_template(&raw_string(raw, &["title", "question", "name"]));
        for ch in raw_string_slice(raw, &["outcomes", "options", "choices"]) {
            let nt = normalize_template(&ch);
            if !nt.is_empty() {
                base.channel_tags.push(nt);
            }
        }
        base.duration_seconds = raw_int(raw, &["duration", "predictionWindow", "durationSeconds"])
            .filter(|&d| d > 0)
            .unwrap_or(120) as i32;
    } else if src_type.contains("predictions.resolve")
        || src_type.contains("predictions.cancel")
        || src_type.contains("predictions.lock")
    {
        base.operation = "end_prediction".to_string();
        base.target = normalize_template(&raw_string(raw, &["predictionId", "id"]));
        if src_type.contains("resolve") {
            base.mode = "RESOLVED".to_string();
            base.reason = normalize_template(&raw_string(
                raw,
                &["winningOutcomeId", "winningId", "outcomeId"],
            ));
        } else if src_type.contains("lock") {
            base.mode = "LOCKED".to_string();
        } else {
            base.mode = "CANCELED".to_string();
        }
    } else if src_type.contains("rewards.updatecost")
        || src_type.contains("rewards.updatetitle")
        || src_type.contains("rewards.updateprompt")
        || src_type.contains("rewards.updatecooldown")
        || src_type.contains("rewards.updatebackgroundcolor")
    {
        base.operation = "update_reward".to_string();
        base.reward_id =
            normalize_template(&raw_string(raw, &["rewardId", "rewardName", "title", "id"]));
        if src_type.contains("updatecost") {
            base.mode = "cost".to_string();
            if let Some(v) = raw_int(raw, &["cost", "value"]) {
                base.duration_seconds = v as i32;
            }
        } else if src_type.contains("updatetitle") {
            base.mode = "title".to_string();
            base.text = normalize_template(&raw_string(raw, &["newTitle", "title", "value"]));
        } else if src_type.contains("updateprompt") {
            base.mode = "prompt".to_string();
            base.reason = normalize_template(&raw_string(raw, &["prompt", "value"]));
        } else if src_type.contains("updatecooldown") {
            base.mode = "cooldown".to_string();
            if let Some(v) = raw_int(raw, &["cooldown", "value", "seconds"]) {
                base.duration_seconds = v as i32;
            }
        } else if src_type.contains("updatebackgroundcolor") {
            base.mode = "color".to_string();
            base.value =
                normalize_template(&raw_string(raw, &["backgroundColor", "color", "value"]));
        }
    } else if src_type.contains("reward") {
        base.operation = "toggle_reward".to_string();
        base.reward_id =
            normalize_template(&raw_string(raw, &["rewardId", "rewardName", "title", "id"]));
        base.mode = if src_type.contains("unpause") {
            "unpause".to_string()
        } else if src_type.contains("pause") {
            if raw_bool(raw, &["paused", "state"]) == Some(false) {
                "unpause".to_string()
            } else {
                "pause".to_string()
            }
        } else if src_type.contains("disable") {
            "disable".to_string()
        } else if src_type.contains("enable") {
            "enable".to_string()
        } else {
            resolve_obs_tri_state_mode(raw, "state", "enabled", "enable", "disable", "toggle").0
        };
    } else if src_type.contains("clearchat") {
        base.operation = "clear_chat".to_string();
    } else if src_type.contains("slowmode")
        || src_type.contains("emoteonly")
        || src_type.contains("followeronly")
        || src_type.contains("subonly")
        || src_type.contains("uniquechat")
    {
        base.operation = "chat_mode".to_string();
        let (_, on) = resolve_obs_tri_state_mode(raw, "state", "enabled", "on", "off", "toggle");
        if let Some(dur) = raw_int(raw, &["duration", "delay", "seconds"]) {
            if dur > 0 {
                base.duration_seconds = dur as i32;
            }
        }
        let prefix = if src_type.contains("emote") {
            "emote"
        } else if src_type.contains("follower") {
            "follower"
        } else if src_type.contains("subonly") {
            "sub"
        } else if src_type.contains("unique") {
            "unique"
        } else {
            "slow"
        };
        base.mode = if on {
            format!("{prefix}_on")
        } else {
            format!("{prefix}_off")
        };
    } else if src_type.contains("shieldmode") {
        base.operation = "shield_mode".to_string();
        let (mut mode, _) =
            resolve_obs_tri_state_mode(raw, "state", "enabled", "on", "off", "toggle");
        if mode == "toggle" {
            mode = "on".to_string();
        }
        base.mode = mode;
    } else if src_type.contains("commercial") {
        base.operation = "commercial".to_string();
        if let Some(dur) = raw_int(raw, &["length", "duration", "seconds"]) {
            if dur > 0 {
                base.duration_seconds = dur as i32;
            }
        }
    } else if src_type.contains("adbreak") {
        base.operation = "ad_break".to_string();
        if let Some(dur) = raw_int(raw, &["length", "duration", "seconds"]) {
            if dur > 0 {
                base.duration_seconds = dur as i32;
            }
        }
    } else if src_type.contains("raid") {
        base.operation = "raid".to_string();
        if src_type.contains("cancel") {
            base.mode = "cancel".to_string();
        } else {
            base.mode = "start".to_string();
            base.target = normalize_template(&raw_string(
                raw,
                &["userName", "targetUser", "user", "target"],
            ));
        }
    } else if src_type.contains("youtube.broadcast") || src_type.contains("youtube.channel") {
        base.platform = "youtube".to_string();
        base.operation = "update_broadcast".to_string();
        base.text = normalize_template(&raw_string(raw, &["title", "streamTitle", "text"]));
        base.reason = normalize_template(&raw_string(raw, &["description"]));
    } else {
        base.operation = "update_channel_info".to_string();
        base.text = normalize_template(&raw_string(raw, &["title", "streamTitle", "text"]));
        base.channel_category =
            normalize_template(&raw_string(raw, &["category", "game", "gameName"]));
        for tag in raw_string_slice(raw, &["tags"]) {
            let nt = normalize_template(&tag);
            if !nt.is_empty() {
                base.channel_tags.push(nt);
            }
        }
    }
}

fn map_file_io_sub_action(
    mut base: BotSubActionDef,
    mut rep: SubActionReport,
    src_type: &str,
    src_name: &str,
    sa: &SBSubAction,
    raw: &Map<String, Value>,
) -> (BotSubActionDef, SubActionReport) {
    base.kind = "file_io".to_string();
    base.file_path = normalize_template(&raw_string(
        raw,
        &[
            "file",
            "filePath",
            "path",
            "fileName",
            "folder",
            "folderPath",
        ],
    ));
    base.save_var = normalize_template(&raw_string(
        raw,
        &[
            "variableName",
            "destinationVariable",
            "outputVariable",
            "saveVar",
        ],
    ));
    let t_int = sa.kind.has_int.then_some(sa.kind.int);

    if t_int == Some(1039) || src_type.contains("fileexists") {
        base.operation = "file_exists".to_string();
        if base.save_var.is_empty() {
            base.save_var = "fileExists".to_string();
        }
    } else if t_int == Some(1040) || src_type.contains("folderexists") {
        base.operation = "folder_exists".to_string();
        if base.save_var.is_empty() {
            base.save_var = "folderExists".to_string();
        }
    } else if t_int == Some(5) || src_type.contains("readrandomline") {
        base.operation = "read_random_line".to_string();
        if let Some(cnt) = raw_int(raw, &["count"]) {
            if cnt > 0 {
                base.count = cnt as i32;
            }
        }
        if base.save_var.is_empty() {
            base.save_var = "randomLine".to_string();
        }
    } else if t_int == Some(1021) || src_type.contains("readspecificline") {
        base.operation = "read_line".to_string();
        base.value = normalize_template(&raw_string(
            raw,
            &["count", "lineNumber", "line", "index", "value"],
        ));
    } else if t_int == Some(1006)
        || src_type.contains("readlines")
        || src_type.contains("readfromfile")
    {
        base.operation = "read_lines".to_string();
    } else {
        let app = raw_bool(raw, &["append"]).unwrap_or(false);
        base.operation = if app || src_type.contains("append") {
            "append_line"
        } else {
            "write_line"
        }
        .to_string();
        base.text = normalize_template(&raw_string(
            raw,
            &["value", "text", "content", "line", "message"],
        ));
    }

    rep.target_kind = "file_io".to_string();
    if base.file_path.trim().is_empty() {
        rep.status = SupportStatus::Partial;
        rep.note = format!("{src_name}: missing file path");
    } else {
        rep.status = SupportStatus::Supported;
    }
    (base, rep)
}

fn map_bot_control_sub_action(
    mut base: BotSubActionDef,
    mut rep: SubActionReport,
    src_type: &str,
    src_name: &str,
    sa: &SBSubAction,
    raw: &Map<String, Value>,
) -> (BotSubActionDef, SubActionReport) {
    base.kind = "bot_control".to_string();
    rep.target_kind = "bot_control".to_string();

    let resolve_mode = || -> String {
        if src_type.contains("disable") {
            "disable".to_string()
        } else if src_type.contains("enable") {
            "enable".to_string()
        } else {
            resolve_obs_tri_state_mode(raw, "state", "enabled", "enable", "disable", "toggle").0
        }
    };

    let t_int = sa.kind.has_int.then_some(sa.kind.int);
    match t_int {
        Some(8) => {
            base.operation = "set_timer_enabled".to_string();
            base.target = normalize_template(&raw_string(
                raw,
                &["timerId", "timerName", "name", "target"],
            ));
            base.mode = resolve_sb_numeric_enable_state(raw);
        }
        Some(9) => {
            base.operation = "set_command_enabled".to_string();
            base.target = normalize_template(&raw_string(
                raw,
                &["commandId", "commandName", "command", "name", "target"],
            ));
            base.mode = resolve_sb_numeric_enable_state(raw);
        }
        Some(1004) => {
            base.operation = "set_action_enabled".to_string();
            base.target = normalize_template(&raw_string(
                raw,
                &["actionId", "actionName", "name", "target"],
            ));
            base.mode = resolve_sb_numeric_enable_state(raw);
        }
        Some(553) => {
            base.operation = "add_user_to_group".to_string();
            base.target = normalize_template(&raw_string(raw, &["groupName", "group", "name"]));
            base.key = normalize_template(&raw_string(
                raw,
                &["userLogin", "userName", "user", "targetUser"],
            ));
            base.platform = detect_platform_from_type(src_type, raw);
        }
        Some(558) => {
            base.operation = "user_in_group".to_string();
            base.target = normalize_template(&raw_string(raw, &["groupName", "group", "name"]));
            base.key = normalize_template(&raw_string(
                raw,
                &["userLogin", "userName", "user", "targetUser"],
            ));
            base.platform = detect_platform_from_type(src_type, raw);
        }
        Some(1013) => {
            base.operation = "get_commands".to_string();
            base.target = normalize_template(&raw_string(raw, &["groupName", "group"]));
            base.save_var = normalize_template(&raw_string(
                raw,
                &["variableName", "destinationVariable", "saveVar"],
            ));
            if base.save_var.is_empty() {
                base.save_var = "commands".to_string();
            }
        }
        _ if src_type.contains("actiongroup") => {
            base.operation = "set_action_group_enabled".to_string();
            base.target =
                normalize_template(&raw_string(raw, &["group", "groupName", "name", "target"]));
            base.mode = resolve_mode();
        }
        _ if src_type.contains("actionstate")
            || src_type.contains("enableaction")
            || src_type.contains("disableaction") =>
        {
            base.operation = "set_action_enabled".to_string();
            base.target = normalize_template(&raw_string(
                raw,
                &["actionId", "actionName", "name", "target"],
            ));
            base.mode = resolve_mode();
        }
        _ if src_type.contains("getcommands") => {
            base.operation = "get_commands".to_string();
            base.target = normalize_template(&raw_string(raw, &["groupName", "group"]));
            base.save_var = normalize_template(&raw_string(
                raw,
                &["variableName", "destinationVariable", "saveVar"],
            ));
            if base.save_var.is_empty() {
                base.save_var = "commands".to_string();
            }
        }
        _ if src_type.contains("command") => {
            base.operation = "set_command_enabled".to_string();
            base.target = normalize_template(&raw_string(
                raw,
                &["commandId", "commandName", "command", "name", "target"],
            ));
            base.mode = resolve_mode();
        }
        _ if src_type.contains("timer") => {
            base.operation = "set_timer_enabled".to_string();
            base.target = normalize_template(&raw_string(
                raw,
                &["timerId", "timerName", "name", "target"],
            ));
            base.mode = resolve_mode();
        }
        _ if src_type.contains("useringroup") => {
            base.operation = "user_in_group".to_string();
            base.target = normalize_template(&raw_string(raw, &["groupName", "group", "name"]));
            base.key = normalize_template(&raw_string(
                raw,
                &["userLogin", "userName", "user", "targetUser"],
            ));
            base.platform = detect_platform_from_type(src_type, raw);
        }
        _ if src_type.contains("addusertogroup") => {
            base.operation = "add_user_to_group".to_string();
            base.target = normalize_template(&raw_string(raw, &["groupName", "group", "name"]));
            base.key = normalize_template(&raw_string(
                raw,
                &["userLogin", "userName", "user", "targetUser"],
            ));
            base.platform = detect_platform_from_type(src_type, raw);
        }
        _ if src_type.contains("removeuserfromgroup") => {
            base.operation = "remove_user_from_group".to_string();
            base.target = normalize_template(&raw_string(raw, &["groupName", "group", "name"]));
            base.key = normalize_template(&raw_string(raw, &["userName", "user", "targetUser"]));
            base.platform = detect_platform_from_type(src_type, raw);
        }
        _ if src_type.contains("cleargroup") => {
            base.operation = "clear_group".to_string();
            base.target = normalize_template(&raw_string(raw, &["groupName", "group", "name"]));
        }
        _ if src_type.contains("pauseallqueues") => {
            base.operation = "pause_all_queues".to_string();
        }
        _ if src_type.contains("resumeallqueues") => {
            base.operation = "resume_all_queues".to_string();
        }
        _ if src_type.contains("pausequeue") => {
            base.operation = "pause_queue".to_string();
            base.target =
                normalize_template(&raw_string(raw, &["queueId", "queueName", "queue", "name"]));
        }
        _ if src_type.contains("clearqueue") => {
            base.operation = "resume_queue".to_string();
            base.mode = "clear".to_string();
            base.target =
                normalize_template(&raw_string(raw, &["queueId", "queueName", "queue", "name"]));
        }
        _ if src_type.contains("resumequeue") => {
            base.operation = "resume_queue".to_string();
            base.target =
                normalize_template(&raw_string(raw, &["queueId", "queueName", "queue", "name"]));
        }
        _ => {}
    }

    if base.operation.is_empty() {
        rep.status = SupportStatus::Partial;
        rep.note = format!("{src_name}: unrecognized bot control operation");
    } else {
        rep.status = SupportStatus::Supported;
    }
    (base, rep)
}

fn map_discord_webhook_sub_action(
    mut base: BotSubActionDef,
    mut rep: SubActionReport,
    src_name: &str,
    raw: &Map<String, Value>,
) -> (BotSubActionDef, SubActionReport) {
    let webhook_url = normalize_template(&raw_string(raw, &["webhookUrl", "url", "webhook"]));
    let content = normalize_template(&raw_string(raw, &["content", "message", "text"]));
    let mut payload = Map::new();
    payload.insert("content".to_string(), json!(content));
    let uname = normalize_template(&raw_string(raw, &["username", "botName"]));
    if !uname.is_empty() {
        payload.insert("username".to_string(), json!(uname));
    }
    base.kind = "http_request".to_string();
    base.method = "POST".to_string();
    base.url = webhook_url.clone();
    base.headers
        .insert("Content-Type".to_string(), "application/json".to_string());
    base.body = Value::Object(payload).to_string();
    rep.target_kind = "http_request".to_string();
    if webhook_url.trim().is_empty() {
        rep.status = SupportStatus::Partial;
        rep.note = format!("{src_name}: Discord webhook URL is empty");
    } else {
        rep.status = SupportStatus::Supported;
    }
    (base, rep)
}

fn is_valid_sb_action_ref(id: &str) -> bool {
    let trimmed = id.trim();
    !trimmed.is_empty() && trimmed != SB_NIL_GUID
}

fn resolve_sb_numeric_enable_state(raw: &Map<String, Value>) -> String {
    if let Some(st_val) = raw_int(raw, &["state"]) {
        return match st_val {
            0 => "enable",
            1 => "disable",
            _ => "toggle",
        }
        .to_string();
    }
    resolve_obs_tri_state_mode(raw, "state", "enabled", "enable", "disable", "toggle").0
}

fn resolve_sb_numeric_chat_mode_on(raw: &Map<String, Value>) -> bool {
    if let Some(st_val) = raw_int(raw, &["status"]) {
        return st_val == 0;
    }
    if let Some(b) = raw_bool(raw, &["enabled"]) {
        return b;
    }
    resolve_obs_tri_state_mode(raw, "state", "enabled", "on", "off", "toggle").1
}

fn parse_sb_obs_raw_payload(raw: &Map<String, Value>) -> (String, String) {
    let mut req_type = raw_string(raw, &["requestType", "request"]);
    let mut req_data = raw_string(raw, &["requestData", "data", "payload"]);
    let raw_blob = raw_string(raw, &["raw"]);
    let trimmed = raw_blob.trim();
    if trimmed.is_empty() {
        return (req_type, req_data);
    }
    if let Ok(Value::Object(parsed)) = serde_json::from_str::<Value>(trimmed) {
        if !parsed.is_empty() {
            if req_type.is_empty() {
                req_type = raw_string(&parsed, &["requestType", "request"]);
            }
            if req_data.is_empty() {
                if let Some(rd) = parsed.get("requestData") {
                    if !rd.is_null() {
                        req_data = match rd {
                            Value::String(s) => s.clone(),
                            other => other.to_string(),
                        };
                    }
                }
            }
            return (req_type, req_data);
        }
    }
    if req_data.is_empty() {
        req_data = trimmed.to_string();
    }
    (req_type, req_data)
}

fn map_quote_sub_action(
    mut base: BotSubActionDef,
    mut rep: SubActionReport,
    src_type: &str,
    sa: &SBSubAction,
    raw: &Map<String, Value>,
) -> (BotSubActionDef, SubActionReport) {
    base.kind = "quote".to_string();
    rep.target_kind = "quote".to_string();
    let t_int = sa.kind.has_int.then_some(sa.kind.int);

    if t_int == Some(1036) || src_type.contains("deletequote") {
        base.operation = "delete".to_string();
        base.value = normalize_template(&raw_string(raw, &["quoteId", "id", "value"]));
    } else if t_int == Some(1037) || src_type.contains("addquote") {
        base.operation = "add".to_string();
        let q_var = raw_string(raw, &["quoteVariable", "variableName"])
            .trim()
            .trim_matches('%')
            .to_string();
        base.key = q_var.clone();
        base.text = normalize_template(&raw_string(raw, &["quote", "text", "message"]));
        if base.text.is_empty() && !q_var.is_empty() {
            base.text = format!("%{q_var}%");
        }
    } else {
        base.operation = "get".to_string();
        let qt = raw_int(raw, &["quoteType"]);
        let q_id = normalize_template(&raw_string(raw, &["quoteId", "id"]));
        if qt == Some(1) || (qt.is_none() && !q_id.is_empty() && q_id != "0") {
            base.mode = "by_id".to_string();
            base.value = q_id;
        } else {
            base.mode = "random".to_string();
        }
    }
    rep.status = SupportStatus::Supported;
    (base, rep)
}

fn map_deck_visual_sub_action(
    mut base: BotSubActionDef,
    mut rep: SubActionReport,
    src_type: &str,
    src_name: &str,
    sa: &SBSubAction,
    raw: &Map<String, Value>,
) -> (BotSubActionDef, SubActionReport) {
    base.kind = "deck_visual".to_string();
    rep.target_kind = "deck_visual".to_string();
    base.target_action_id = raw_string(raw, &["buttonId", "actionId", "target"])
        .trim()
        .to_string();
    let mut dv = BotDeckVisualDef::default();
    if let Some(st_val) = raw_int(raw, &["state"]) {
        dv.state = st_val as i32;
    }
    let t_int = sa.kind.has_int.then_some(sa.kind.int);
    if t_int == Some(11001) || src_type.contains("settitle") {
        dv.title = normalize_template(&raw_string(raw, &["title", "text"]));
    } else if t_int == Some(11002) || src_type.contains("setbackground") {
        dv.background_color = normalize_template(&raw_string(raw, &["color", "backgroundColor"]));
        let img = raw_string(raw, &["image"]);
        if !img.trim().is_empty() && dv.background_color.is_empty() {
            rep.note = format!(
                "{src_name}: Stream Deck background image path cannot be imported; set a hex color or icon preset"
            );
        }
    } else if t_int == Some(11008) || src_type.contains("setvalue") {
        dv.subtitle = normalize_template(&raw_string(raw, &["value", "text"]));
    }
    base.deck_visual = Some(dv);
    rep.status = SupportStatus::Supported;
    (base, rep)
}

struct MappedTriggerResult {
    cmd: Option<BotCommandDef>,
    trigger: Option<BotTriggerDef>,
    timer: Option<BotTimerDef>,
    report: TriggerReport,
}

fn map_trigger(
    idx: usize,
    act_id: &str,
    tr: &SBTrigger,
    cmd_by_id: &HashMap<String, &SBCommand>,
    linked_cmd_ids: &mut HashSet<String>,
    timer_by_id: &HashMap<String, &SBTimer>,
    linked_timer_ids: &mut HashSet<String>,
) -> MappedTriggerResult {
    let src_type = normalize_sb_ident(&tr.kind.as_string());
    let mut src_name = tr.name.trim().to_string();
    if src_name.is_empty() {
        src_name = tr.kind.as_string();
    }
    if src_name.is_empty() {
        src_name = format!("Trigger {}", idx + 1);
    }

    // Command trigger referencing an exported commandId (402 is Command Cooldown).
    let cmd_id = tr.command_id.trim();
    if !cmd_id.is_empty() && (!tr.kind.has_int || tr.kind.int != 402) {
        if let Some(&sb_cmd) = cmd_by_id.get(cmd_id) {
            linked_cmd_ids.insert(cmd_id.to_string());
            if let Some(mapped_cmd) = map_sb_command(idx, sb_cmd, act_id) {
                let display_name = if !tr.name.trim().is_empty() {
                    tr.name.trim().to_string()
                } else if !mapped_cmd.name.is_empty() {
                    mapped_cmd.name.clone()
                } else {
                    mapped_cmd.trigger.clone()
                };
                let trig_str = mapped_cmd.trigger.clone();
                return MappedTriggerResult {
                    cmd: Some(mapped_cmd),
                    trigger: None,
                    timer: None,
                    report: TriggerReport {
                        source_name: display_name,
                        source_type: tr.kind.as_string(),
                        target_summary: format!("Command {trig_str}"),
                        status: SupportStatus::Supported,
                        note: String::new(),
                    },
                };
            }
        }
        return MappedTriggerResult {
            cmd: None,
            trigger: None,
            timer: None,
            report: TriggerReport {
                source_name: src_name.clone(),
                source_type: tr.kind.as_string(),
                target_summary: String::new(),
                status: SupportStatus::Partial,
                note: format!("Trigger {src_name:?} references missing command ID {cmd_id:?}"),
            },
        };
    }

    // Timed Action trigger inline or referencing an exported timerId.
    if (tr.kind.has_int && tr.kind.int == 701)
        || matches_any_sub_type(
            &src_type,
            &["core.timedaction", "core.timer", "timedaction", "timer"],
        )
    {
        let timer_id = raw_string(&tr.raw, &["timerId", "timer_id"]);
        let timer_id = timer_id.trim();
        if !timer_id.is_empty() {
            if let Some(&sb_tmr) = timer_by_id.get(timer_id) {
                linked_timer_ids.insert(timer_id.to_string());
                let mut mapped_timer = map_sb_timer(idx, sb_tmr);
                mapped_timer.action_id = act_id.to_string();
                let disp_name = if sb_tmr.name.trim().is_empty() {
                    src_name.clone()
                } else {
                    sb_tmr.name.trim().to_string()
                };
                let interval = mapped_timer.interval_seconds;
                return MappedTriggerResult {
                    cmd: None,
                    trigger: None,
                    timer: Some(mapped_timer),
                    report: TriggerReport {
                        source_name: disp_name,
                        source_type: tr.kind.as_string(),
                        target_summary: format!("Timer every {interval}s"),
                        status: SupportStatus::Supported,
                        note: String::new(),
                    },
                };
            }
        }
        return build_inline_timer_result(idx, act_id, &src_name, tr);
    }

    // Custom / Code event triggers.
    if matches_any_sub_type(
        &src_type,
        &[
            "core.custom",
            "general.custom",
            "customevent",
            "customcodeevent",
        ],
    ) {
        let ev_name = raw_string(
            &tr.raw,
            &["eventName", "customEvent", "triggerName", "name"],
        );
        let ev_name = if ev_name.is_empty() {
            "custom"
        } else {
            &ev_name
        };
        return build_custom_trigger_result(idx, act_id, &src_name, ev_name, tr);
    }

    // Numeric Streamer.bot 1.0.x EventType trigger IDs.
    if tr.kind.has_int {
        if let Some(res) = map_numeric_trigger(idx, act_id, &src_name, tr) {
            return res;
        }
    }

    // OBS triggers.
    if src_type.starts_with("obs.") {
        let obs_kind = if src_type.contains("scenechanged")
            || src_type.contains("currentprogramscenechanged")
        {
            "CurrentProgramSceneChanged"
        } else if src_type.contains("mutestatechanged")
            || src_type.contains("inputmutestatechanged")
        {
            "InputMuteStateChanged"
        } else if src_type.contains("streamstarted")
            || src_type.contains("streamstopped")
            || src_type.contains("streamstatechanged")
        {
            "StreamStateChanged"
        } else if src_type.contains("recordstarted")
            || src_type.contains("recordstopped")
            || src_type.contains("recordstatechanged")
        {
            "RecordStateChanged"
        } else if src_type.contains("sceneitemenablestatechanged") {
            "SceneItemEnableStateChanged"
        } else {
            ""
        };
        if !obs_kind.is_empty() {
            return build_obs_trigger_result(idx, act_id, &src_name, obs_kind, tr);
        }
    }

    // Platform event triggers (Twitch / YouTube / Kick).
    if let Some((plat, ev_kind)) = map_platform_trigger_kind(&src_type) {
        return build_platform_trigger_result(idx, act_id, &src_name, plat, ev_kind, tr);
    }

    MappedTriggerResult {
        cmd: None,
        trigger: None,
        timer: None,
        report: TriggerReport {
            source_name: src_name.clone(),
            source_type: tr.kind.as_string(),
            target_summary: String::new(),
            status: SupportStatus::Unsupported,
            note: format!(
                "Trigger {src_name:?} ({}): no native TownCrier equivalent",
                tr.kind.as_string()
            ),
        },
    }
}

fn build_inline_timer_result(
    idx: usize,
    act_id: &str,
    src_name: &str,
    tr: &SBTrigger,
) -> MappedTriggerResult {
    let interval = raw_int(&tr.raw, &["interval", "seconds", "intervalSeconds"])
        .filter(|&s| s > 0)
        .unwrap_or(300) as i32;
    let lines = raw_int(&tr.raw, &["lines", "minLines", "minChatLines"]).unwrap_or(0) as i32;
    let live_only = raw_bool(&tr.raw, &["liveOnly", "onlineOnly"]).unwrap_or(false);
    let tmr = BotTimerDef {
        id: format!("{act_id}-tmr-{}", idx + 1),
        name: src_name.to_string(),
        enabled: tr.is_enabled(),
        interval_seconds: interval,
        live_only,
        min_chat_lines: lines,
        action_id: act_id.to_string(),
        ..Default::default()
    };
    MappedTriggerResult {
        cmd: None,
        trigger: None,
        timer: Some(tmr),
        report: TriggerReport {
            source_name: src_name.to_string(),
            source_type: tr.kind.as_string(),
            target_summary: format!("Timer every {interval}s"),
            status: SupportStatus::Supported,
            note: String::new(),
        },
    }
}

fn build_custom_trigger_result(
    idx: usize,
    act_id: &str,
    src_name: &str,
    ev_name: &str,
    tr: &SBTrigger,
) -> MappedTriggerResult {
    let trg = BotTriggerDef {
        id: format!("{act_id}-trg-{}", idx + 1),
        name: src_name.to_string(),
        enabled: tr.is_enabled(),
        source: "plugin_trigger".to_string(),
        event_kind: ev_name.to_string(),
        action_id: act_id.to_string(),
        ..Default::default()
    };
    MappedTriggerResult {
        cmd: None,
        trigger: Some(trg),
        timer: None,
        report: TriggerReport {
            source_name: src_name.to_string(),
            source_type: tr.kind.as_string(),
            target_summary: format!("Custom Trigger {ev_name}"),
            status: SupportStatus::Supported,
            note: String::new(),
        },
    }
}

fn build_obs_trigger_result(
    idx: usize,
    act_id: &str,
    src_name: &str,
    obs_kind: &str,
    tr: &SBTrigger,
) -> MappedTriggerResult {
    let trg = BotTriggerDef {
        id: format!("{act_id}-trg-{}", idx + 1),
        name: src_name.to_string(),
        enabled: tr.is_enabled(),
        source: "obs_event".to_string(),
        event_kind: obs_kind.to_string(),
        obs_input_filter: raw_string(&tr.raw, &["sceneName", "inputName", "sourceName"]),
        action_id: act_id.to_string(),
        ..Default::default()
    };
    MappedTriggerResult {
        cmd: None,
        trigger: Some(trg),
        timer: None,
        report: TriggerReport {
            source_name: src_name.to_string(),
            source_type: tr.kind.as_string(),
            target_summary: format!("OBS {obs_kind}"),
            status: SupportStatus::Supported,
            note: String::new(),
        },
    }
}

fn build_platform_trigger_result(
    idx: usize,
    act_id: &str,
    src_name: &str,
    plat: &str,
    ev_kind: &str,
    tr: &SBTrigger,
) -> MappedTriggerResult {
    let mut trg = BotTriggerDef {
        id: format!("{act_id}-trg-{}", idx + 1),
        name: src_name.to_string(),
        enabled: tr.is_enabled(),
        source: "platform_event".to_string(),
        event_kind: ev_kind.to_string(),
        platform: plat.to_string(),
        reward_filter: raw_string(&tr.raw, &["rewardId", "rewardName", "rewardTitle"]),
        action_id: act_id.to_string(),
        ..Default::default()
    };
    if let Some(min_amt) = raw_float(&tr.raw, &["min", "minAmount", "minBits", "minViewers"]) {
        if min_amt > 0.0 {
            trg.min_amount = min_amt;
        }
    }
    if let Some(max_amt) = raw_float(&tr.raw, &["max", "maxAmount", "maxBits", "maxViewers"]) {
        if max_amt > 0.0 {
            trg.max_amount = max_amt;
        }
    }
    let plat_cap = format!("{}{}", plat[..1].to_ascii_uppercase(), &plat[1..]);
    MappedTriggerResult {
        cmd: None,
        trigger: Some(trg),
        timer: None,
        report: TriggerReport {
            source_name: src_name.to_string(),
            source_type: tr.kind.as_string(),
            target_summary: format!("{plat_cap} {ev_kind}"),
            status: SupportStatus::Supported,
            note: String::new(),
        },
    }
}

fn sb_numeric_platform_trigger(id: i64) -> Option<(&'static str, &'static str)> {
    Some(match id {
        // Twitch
        101 => ("twitch", "follow"),
        102 => ("twitch", "cheer"),
        103 => ("twitch", "sub"),
        104 => ("twitch", "resub"),
        105 => ("twitch", "gift_sub"),
        106 => ("twitch", "gift_sub"),
        107 => ("twitch", "raid"),
        108 => ("twitch", "hype_train_start"),
        111 => ("twitch", "hype_train_end"),
        112 => ("twitch", "redemption"),
        118 => ("twitch", "stream_update"),
        120 => ("twitch", "first_words"),
        124 => ("twitch", "present_viewers"),
        133 => ("twitch", "message"),
        136 => ("twitch", "user_timed_out"),
        138 => ("twitch", "announcement"),
        139 => ("twitch", "ad_run"),
        141 => ("twitch", "charity_donation"),
        145 => ("twitch", "user_unbanned"),
        154 => ("twitch", "stream_online"),
        155 => ("twitch", "stream_offline"),
        159 => ("twitch", "outgoing_raid"),
        173 => ("twitch", "broadcaster_authenticated"),
        194 => ("twitch", "redemption"),
        196 => ("twitch", "redemption"),
        // YouTube
        4003 => ("youtube", "message"),
        4006 => ("youtube", "super_chat"),
        4007 => ("youtube", "super_sticker"),
        4008 => ("youtube", "sub"),
        4009 => ("youtube", "resub"),
        4014 => ("youtube", "gift_sub"),
        4015 => ("youtube", "gift_sub"),
        4017 => ("youtube", "present_viewers"),
        // Kick
        35009 => ("kick", "present_viewers"),
        35010 => ("kick", "message"),
        35011 => ("kick", "follow"),
        35014 => ("kick", "sub"),
        35015 => ("kick", "resub"),
        35016 => ("kick", "gift_sub"),
        35017 => ("kick", "gift_sub"),
        35024 => ("kick", "redemption"),
        35025 => ("kick", "cheer"),
        // Donation integrations
        201 => ("streamlabs", "donation"),
        1201 => ("streamelements", "donation"),
        7001 => ("kofi", "donation"),
        _ => return None,
    })
}

fn map_numeric_trigger(
    idx: usize,
    act_id: &str,
    src_name: &str,
    tr: &SBTrigger,
) -> Option<MappedTriggerResult> {
    let res = match tr.kind.int {
        401 => MappedTriggerResult {
            cmd: None,
            trigger: None,
            timer: None,
            report: TriggerReport {
                source_name: src_name.to_string(),
                source_type: tr.kind.as_string(),
                target_summary: String::new(),
                status: SupportStatus::Partial,
                note: format!("Trigger {src_name:?} references missing command ID"),
            },
        },
        402 => build_custom_trigger_result(idx, act_id, src_name, "command_cooldown", tr),
        504 => build_custom_trigger_result(idx, act_id, src_name, "file_watcher", tr),
        602 => build_custom_trigger_result(idx, act_id, src_name, "quote_show", tr),
        803 => build_custom_trigger_result(idx, act_id, src_name, "ws_client_opened", tr),
        804 => build_custom_trigger_result(idx, act_id, src_name, "ws_client_closed", tr),
        805 => build_custom_trigger_result(idx, act_id, src_name, "ws_client_message", tr),
        701 => build_inline_timer_result(idx, act_id, src_name, tr),
        1 | 18001 | 18002 => {
            let ev_name =
                raw_string(&tr.raw, &["eventName", "customEvent", "triggerName", "name"]);
            let ev_name = if ev_name.is_empty() { "custom" } else { &ev_name };
            build_custom_trigger_result(idx, act_id, src_name, ev_name, tr)
        }
        14001 => build_obs_trigger_result(idx, act_id, src_name, "ObsConnected", tr),
        14002 => build_obs_trigger_result(idx, act_id, src_name, "ObsDisconnected", tr),
        14004 => build_obs_trigger_result(idx, act_id, src_name, "CurrentProgramSceneChanged", tr),
        14005 | 14006 => build_obs_trigger_result(idx, act_id, src_name, "StreamStateChanged", tr),
        14007 | 14008 => build_obs_trigger_result(idx, act_id, src_name, "RecordStateChanged", tr),
        14003 => {
            let obs_kind = raw_string(&tr.raw, &["eventName", "eventType"]);
            let obs_kind = if obs_kind.is_empty() {
                "ObsEvent"
            } else {
                &obs_kind
            };
            build_obs_trigger_result(idx, act_id, src_name, obs_kind, tr)
        }
        25009 => MappedTriggerResult {
            cmd: None,
            trigger: None,
            timer: None,
            report: TriggerReport {
                source_name: src_name.to_string(),
                source_type: tr.kind.as_string(),
                target_summary: String::new(),
                status: SupportStatus::Partial,
                note: format!(
                    "Trigger {src_name:?} (Trovo Present Viewers): Trovo is not a TownCrier platform"
                ),
            },
        },
        other => {
            let (plat, ev_kind) = sb_numeric_platform_trigger(other)?;
            build_platform_trigger_result(idx, act_id, src_name, plat, ev_kind, tr)
        }
    };
    Some(res)
}

fn map_platform_trigger_kind(src_type: &str) -> Option<(&'static str, &'static str)> {
    let platform = if src_type.starts_with("twitch.") {
        "twitch"
    } else if src_type.starts_with("youtube.") {
        "youtube"
    } else if src_type.starts_with("kick.") {
        "kick"
    } else {
        return None;
    };

    let event_kind = if src_type.contains("chatmessage") || src_type.contains("message") {
        "message"
    } else if src_type.contains("announcement") {
        "announcement"
    } else if src_type.contains("follow") {
        "follow"
    } else if src_type.contains("resub") {
        "resub"
    } else if src_type.contains("giftsub")
        || src_type.contains("giftbomb")
        || src_type.contains("massgift")
        || src_type.contains("giftmembership")
    {
        "gift_sub"
    } else if src_type.contains("sub") || src_type.contains("member") {
        "sub"
    } else if src_type.contains("cheer")
        || src_type.contains("bits")
        || src_type.contains("kicksgifted")
    {
        "cheer"
    } else if src_type.contains("charity") {
        "charity_donation"
    } else if src_type.contains("raid") {
        "raid"
    } else if src_type.contains("reward") || src_type.contains("redemption") {
        "redemption"
    } else if src_type.contains("superchat") {
        "super_chat"
    } else if src_type.contains("supersticker") {
        "super_sticker"
    } else {
        return None;
    };

    Some((platform, event_kind))
}

fn map_sb_command(idx: usize, cmd: &SBCommand, action_id: &str) -> Option<BotCommandDef> {
    let mut triggers = cmd.commands.clone();
    let raw_main = cmd.command.trim();
    if !raw_main.is_empty() {
        let mut main_list = Vec::new();
        for line in raw_main.split('\n') {
            let clean = line.trim_end_matches('\r').trim();
            if !clean.is_empty() {
                append_if_missing(&mut main_list, clean);
            }
        }
        for t in triggers {
            append_if_missing(&mut main_list, &t);
        }
        triggers = main_list;
    }
    if triggers.is_empty() {
        return None;
    }

    let match_mode = if cmd.mode == 1 {
        "regex"
    } else if cmd.location == 1 {
        "exact"
    } else {
        "prefix"
    };

    let name = if cmd.name.trim().is_empty() {
        triggers[0].clone()
    } else {
        cmd.name.trim().to_string()
    };
    let cmd_id = if cmd.id.trim().is_empty() {
        format!("sb-cmd-{}", idx + 1)
    } else {
        cmd.id.trim().to_string()
    };

    let mut roles = Vec::new();
    for g in &cmd.permitted_groups {
        match g.trim().to_ascii_lowercase().as_str() {
            "broadcaster" | "streamer" | "owner" => append_if_missing(&mut roles, "broadcaster"),
            "moderator" | "moderators" | "mod" | "mods" => append_if_missing(&mut roles, "mod"),
            "vip" | "vips" => append_if_missing(&mut roles, "vip"),
            "subscriber" | "subscribers" | "sub" | "subs" => {
                append_if_missing(&mut roles, "subscriber")
            }
            _ => {}
        }
    }

    let mut platforms = Vec::new();
    for src in &cmd.sources.0 {
        let lower = src.trim().to_ascii_lowercase();
        if lower.contains("twitch") {
            append_if_missing(&mut platforms, "twitch");
        } else if lower.contains("youtube") {
            append_if_missing(&mut platforms, "youtube");
        } else if lower.contains("kick") {
            append_if_missing(&mut platforms, "kick");
        } else if lower.contains("tiktok") {
            append_if_missing(&mut platforms, "tiktok");
        }
    }

    Some(BotCommandDef {
        id: cmd_id,
        name,
        group: cmd.group.trim().to_string(),
        enabled: cmd.is_enabled(),
        trigger: triggers[0].clone(),
        aliases: triggers[1..].to_vec(),
        match_mode: match_mode.to_string(),
        case_sensitive: cmd.case_sensitive,
        global_cooldown_sec: cmd.global_cooldown.max(0),
        user_cooldown_sec: cmd.user_cooldown.max(0),
        allowed_roles: roles,
        platforms,
        action_id: action_id.to_string(),
        ..Default::default()
    })
}

fn map_sb_timer(idx: usize, t: &SBTimer) -> BotTimerDef {
    let id = if t.id.trim().is_empty() {
        format!("sb-tmr-{}", idx + 1)
    } else {
        t.id.trim().to_string()
    };
    let name = if t.name.trim().is_empty() {
        format!("Imported Timer {}", idx + 1)
    } else {
        t.name.trim().to_string()
    };
    let interval = if t.interval <= 0 { 300 } else { t.interval };
    BotTimerDef {
        id,
        name,
        enabled: t.is_enabled(),
        interval_seconds: interval,
        live_only: t.live_only || t.online_only,
        min_chat_lines: t.lines.max(0),
        action_id: t.action_id.trim().to_string(),
        ..Default::default()
    }
}

/// Merges selected items from `res` into `cfg` without overwriting existing items,
/// generating collision-free IDs and remapping `action_id`/`target_action_id` references.
pub fn apply_selection(
    cfg: &mut BotAutomationConfig,
    res: &MappingResult,
    sel: &ImportSelection,
) -> ApplySummary {
    let mut summary = ApplySummary::default();

    let mut used_action_ids: HashSet<String> = cfg.actions.iter().map(|a| a.id.clone()).collect();
    let mut used_cmd_ids: HashSet<String> = cfg.commands.iter().map(|c| c.id.clone()).collect();
    let mut used_trg_ids: HashSet<String> = cfg.triggers.iter().map(|t| t.id.clone()).collect();
    let mut used_tmr_ids: HashSet<String> = cfg.timers.iter().map(|t| t.id.clone()).collect();
    let mut used_queue_ids: HashSet<String> = cfg.queues.iter().map(|q| q.id.clone()).collect();

    for q in &res.queues {
        if q.id.is_empty() || used_queue_ids.contains(&q.id) {
            continue;
        }
        used_queue_ids.insert(q.id.clone());
        cfg.queues.push(q.clone());
        summary.queues_added += 1;
    }

    // Pass 1: assign final collision-free action IDs for all selected actions.
    let mut remapped_action_ids: HashMap<String, String> =
        HashMap::with_capacity(res.actions.len());
    let mut remapped_cmd_ids: HashMap<String, String> = HashMap::new();
    let mut remapped_timer_ids: HashMap<String, String> = HashMap::new();
    let mut selected_indices = Vec::new();
    for (idx, item) in res.actions.iter().enumerate() {
        if let Some(ref set) = sel.selected_action_indices {
            if !set.contains(&idx) {
                continue;
            }
        }
        let new_id = unique_bot_id("sb-act", &item.action.id, &mut used_action_ids);
        remapped_action_ids.insert(item.source_id.clone(), new_id.clone());
        remapped_action_ids.insert(item.action.id.clone(), new_id);
        selected_indices.push(idx);
    }

    let mut precomputed_cmds: BTreeMap<usize, Vec<BotCommandDef>> = BTreeMap::new();
    let mut precomputed_timers: BTreeMap<usize, Vec<BotTimerDef>> = BTreeMap::new();
    for &idx in &selected_indices {
        let item = &res.actions[idx];
        let new_act_id = remapped_action_ids[&item.action.id].clone();
        for cmd in &item.commands {
            let mut c = cmd.clone();
            c.id = unique_bot_id("sb-cmd", &cmd.id, &mut used_cmd_ids);
            c.action_id = new_act_id.clone();
            if sel.enable_imported_commands {
                c.enabled = true;
            }
            if !cmd.id.is_empty() {
                remapped_cmd_ids.insert(cmd.id.clone(), c.id.clone());
            }
            precomputed_cmds.entry(idx).or_default().push(c);
        }
        for tmr in &item.timers {
            let mut t = tmr.clone();
            t.id = unique_bot_id("sb-tmr", &tmr.id, &mut used_tmr_ids);
            t.action_id = new_act_id.clone();
            if !tmr.id.is_empty() {
                remapped_timer_ids.insert(tmr.id.clone(), t.id.clone());
            }
            precomputed_timers.entry(idx).or_default().push(t);
        }
    }

    let mut precomputed_standalone_cmds = Vec::new();
    if sel.include_standalone_commands {
        for cmd in &res.standalone_commands {
            let mut c = cmd.clone();
            c.id = unique_bot_id("sb-cmd", &cmd.id, &mut used_cmd_ids);
            if let Some(target) = remapped_action_ids.get(&c.action_id) {
                c.action_id = target.clone();
            }
            if sel.enable_imported_commands {
                c.enabled = true;
            }
            if !cmd.id.is_empty() {
                remapped_cmd_ids.insert(cmd.id.clone(), c.id.clone());
            }
            precomputed_standalone_cmds.push(c);
        }
    }

    let mut precomputed_standalone_timers = Vec::new();
    if sel.include_standalone_timers {
        for tmr in &res.standalone_timers {
            let mut t = tmr.clone();
            t.id = unique_bot_id("sb-tmr", &tmr.id, &mut used_tmr_ids);
            if let Some(target) = remapped_action_ids.get(&t.action_id) {
                t.action_id = target.clone();
            }
            if !tmr.id.is_empty() {
                remapped_timer_ids.insert(tmr.id.clone(), t.id.clone());
            }
            precomputed_standalone_timers.push(t);
        }
    }

    for &idx in &selected_indices {
        let item = &res.actions[idx];
        let new_act_id = remapped_action_ids[&item.action.id].clone();

        let mut cloned_act = item.action.clone();
        cloned_act.id = new_act_id.clone();
        cloned_act.sub_actions = remap_sub_actions(
            &item.action.sub_actions,
            &new_act_id,
            &remapped_action_ids,
            &remapped_cmd_ids,
            &remapped_timer_ids,
        );
        let bound_cs = count_bound_csharp_sub_actions(&cloned_act.sub_actions);
        let cloned_act_name = cloned_act.name.clone();
        cfg.actions.push(cloned_act);
        summary.actions_added += 1;
        summary.imported_action_ids.push(new_act_id.clone());
        if item.csharp_scripts.len() > bound_cs {
            summary.csharp_skipped += item.csharp_scripts.len() - bound_cs;
        }
        for cs in &item.csharp_scripts {
            if cs.code.trim().is_empty() || cs.id.trim().is_empty() {
                continue;
            }
            let script_act_id = remapped_action_ids
                .get(&cs.action_id)
                .cloned()
                .unwrap_or_else(|| {
                    if cs.action_id.is_empty() {
                        new_act_id.clone()
                    } else {
                        cs.action_id.clone()
                    }
                });
            let def = BotCSharpScriptDef {
                id: cs.id.clone(),
                name: cs.sub_action_name.clone(),
                action_id: script_act_id,
                action_name: cloned_act_name.clone(),
                code: cs.code.clone(),
                references: cs.references.clone(),
            };
            if let Some(existing) = cfg.csharp_scripts.iter_mut().find(|s| s.id == def.id) {
                *existing = def;
            } else {
                cfg.csharp_scripts.push(def);
                summary.scripts_added += 1;
            }
        }

        if let Some(cmds) = precomputed_cmds.remove(&idx) {
            for c in cmds {
                cfg.commands.push(c);
                summary.commands_added += 1;
            }
        }
        for trg in &item.triggers {
            let mut t = trg.clone();
            t.id = unique_bot_id("sb-trg", &trg.id, &mut used_trg_ids);
            t.action_id = new_act_id.clone();
            cfg.triggers.push(t);
            summary.triggers_added += 1;
        }
        if let Some(tmrs) = precomputed_timers.remove(&idx) {
            for t in tmrs {
                cfg.timers.push(t);
                summary.timers_added += 1;
            }
        }
    }

    if sel.include_standalone_commands {
        for c in precomputed_standalone_cmds {
            cfg.commands.push(c);
            summary.commands_added += 1;
        }
    }
    if sel.include_standalone_timers {
        for t in precomputed_standalone_timers {
            cfg.timers.push(t);
            summary.timers_added += 1;
        }
    }
    if sel.enable_bot_engine {
        cfg.enabled = true;
    }
    normalize_bot_automation_config(cfg);
    summary
}

fn count_bound_csharp_sub_actions(subs: &[BotSubActionDef]) -> usize {
    let mut n = 0usize;
    for sa in subs {
        if sa.kind == "plugin_action"
            && (sa.plugin_action_id == "run_csharp_script"
                || sa.plugin_action_id == "run_csharp_method")
        {
            n += 1;
        }
        n += count_bound_csharp_sub_actions(&sa.then_sub_actions);
        n += count_bound_csharp_sub_actions(&sa.else_sub_actions);
        n += count_bound_csharp_sub_actions(&sa.sub_actions);
    }
    n
}

fn remap_sub_actions(
    src: &[BotSubActionDef],
    act_id: &str,
    id_map: &HashMap<String, String>,
    cmd_map: &HashMap<String, String>,
    timer_map: &HashMap<String, String>,
) -> Vec<BotSubActionDef> {
    if src.is_empty() {
        return Vec::new();
    }
    let mut out = Vec::with_capacity(src.len());
    for (i, sa) in src.iter().enumerate() {
        let mut c = sa.clone();
        c.id = format!("{act_id}-sa-{}", i + 1);
        if !sa.target_action_id.is_empty() {
            if let Some(remapped) = id_map.get(&sa.target_action_id) {
                c.target_action_id = remapped.clone();
            }
        }
        if sa.kind == "bot_control" && !sa.target.is_empty() {
            let mapped = match sa.operation.as_str() {
                "set_timer_enabled" => timer_map.get(&sa.target),
                "set_command_enabled" => cmd_map.get(&sa.target),
                "set_action_enabled" => id_map.get(&sa.target),
                _ => None,
            };
            if let Some(remapped) = mapped {
                c.target = remapped.clone();
            }
        }
        let then_prefix = format!("{}-then", c.id);
        let else_prefix = format!("{}-else", c.id);
        let sub_prefix = format!("{}-sub", c.id);
        c.then_sub_actions = remap_sub_actions(
            &sa.then_sub_actions,
            &then_prefix,
            id_map,
            cmd_map,
            timer_map,
        );
        c.else_sub_actions = remap_sub_actions(
            &sa.else_sub_actions,
            &else_prefix,
            id_map,
            cmd_map,
            timer_map,
        );
        c.sub_actions = remap_sub_actions(&sa.sub_actions, &sub_prefix, id_map, cmd_map, timer_map);
        out.push(c);
    }
    out
}

fn unique_bot_id(prefix: &str, preferred: &str, used: &mut HashSet<String>) -> String {
    let base = {
        let t = preferred.trim();
        if t.is_empty() {
            prefix
        } else {
            t
        }
    };
    if used.insert(base.to_string()) {
        return base.to_string();
    }
    let candidate = format!("{prefix}-{base}");
    if used.insert(candidate.clone()) {
        return candidate;
    }
    let mut n = 2usize;
    loop {
        let numbered = format!("{candidate}-{n}");
        if used.insert(numbered.clone()) {
            return numbered;
        }
        n += 1;
    }
}

fn normalize_sb_ident(raw: &str) -> String {
    raw.trim()
        .to_ascii_lowercase()
        .chars()
        .filter(|c| !matches!(c, ' ' | '_' | '-'))
        .collect()
}

fn matches_any_sub_type(norm_type: &str, candidates: &[&str]) -> bool {
    if norm_type.is_empty() {
        return false;
    }
    candidates
        .iter()
        .any(|c| norm_type == normalize_sb_ident(c))
}

fn is_csharp_method_sub_action(norm_type: &str, sa: &SBSubAction) -> bool {
    if sa.kind.has_int && sa.kind.int == 99998 {
        return true;
    }
    matches_any_sub_type(
        norm_type,
        &[
            "core.csharp.executemethod",
            "executemethod",
            "executecsharpmethod",
        ],
    )
}

fn is_csharp_sub_action(norm_type: &str, sa: &SBSubAction) -> bool {
    if sa.kind.has_int && sa.kind.int == 99999 {
        return true;
    }
    if matches_any_sub_type(
        norm_type,
        &[
            "core.csharp.executecode",
            "executecode",
            "executecsharp",
            "csharp",
            "csharpcode",
        ],
    ) {
        return true;
    }
    let code = raw_string(&sa.raw, &["code", "source", "script"]);
    let trimmed = code.trim();
    !trimmed.is_empty()
        && (trimmed.contains("CPH.")
            || trimmed.contains("CPHInline")
            || trimmed.contains("public bool Execute"))
}

fn count_code_lines(code: &str) -> usize {
    let trimmed = code.trim();
    if trimmed.is_empty() {
        0
    } else {
        trimmed.matches('\n').count() + 1
    }
}

fn detect_platform_from_type(norm_type: &str, raw: &Map<String, Value>) -> String {
    let p = raw_string(raw, &["platform"]);
    let p_clean = p.trim().to_ascii_lowercase();
    if !p_clean.is_empty() {
        return p_clean;
    }
    if norm_type.contains("youtube") {
        "youtube".to_string()
    } else if norm_type.contains("kick") {
        "kick".to_string()
    } else if norm_type.contains("tiktok") {
        "tiktok".to_string()
    } else {
        "twitch".to_string()
    }
}

fn resolve_delay_ms(raw: &Map<String, Value>) -> (i32, bool) {
    if let Some(min_v) = raw_int(raw, &["minValue", "minDelay", "min"]) {
        if let Some(max_v) = raw_int(raw, &["maxValue", "maxDelay", "max"]) {
            if max_v > min_v {
                return (min_v.max(0) as i32, true);
            }
        }
    }
    if let Some(v) = raw_int(raw, &["delayMs", "ms", "value", "delay"]) {
        if v >= 0 {
            return (v as i32, false);
        }
    }
    if let Some(sec) = raw_float(raw, &["seconds", "delaySeconds"]) {
        if sec >= 0.0 {
            return ((sec * 1000.0) as i32, false);
        }
    }
    (1000, false)
}

fn append_if_missing(slice: &mut Vec<String>, item: &str) {
    if !slice.iter().any(|s| s == item) {
        slice.push(item.to_string());
    }
}
