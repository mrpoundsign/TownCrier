//! Bot variable refactoring across actions and sub-actions.
//!
//! Ported from Go `pkg/config/bot_var_refactor.go`.

use crate::bot::{
    normalize_bot_var_kind, normalize_bot_var_scope, BotActionDef, BotAutomationConfig,
    BotSubActionDef,
};

/// Summarizes how many actions and individual references were updated when renaming,
/// moving, or retyping a bot variable.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub struct BotVarRefactorStats {
    pub actions_updated: usize,
    pub references_updated: usize,
}

/// Rewrites all references to a Global or Session bot variable across every action and
/// sub-action in `b` when its scope, name, or kind changes.
pub fn refactor_bot_variable_usages(
    b: &mut BotAutomationConfig,
    old_scope: &str,
    old_name: &str,
    new_scope: &str,
    new_name: &str,
    new_kind: &str,
) -> BotVarRefactorStats {
    let mut stats = BotVarRefactorStats::default();
    let from_scope = normalize_bot_var_scope(old_scope, false);
    let to_scope = normalize_bot_var_scope(new_scope, false);
    let from_name = old_name.trim();
    let to_name = new_name.trim();
    if from_name.is_empty() || to_name.is_empty() {
        return stats;
    }
    let target_kind = if new_kind.trim().is_empty() {
        ""
    } else {
        normalize_bot_var_kind(new_kind)
    };

    for action in &mut b.actions {
        let refs = refactor_sub_actions_vars(
            &mut action.sub_actions,
            from_scope,
            from_name,
            to_scope,
            to_name,
            target_kind,
        );
        if refs > 0 {
            stats.actions_updated += 1;
            stats.references_updated += refs;
        }
    }
    stats
}

/// Rewrites all per-action variable references (`%action.<name>%`, `%local.<name>%`,
/// and action-scoped `set_var`/`inc_var` steps) inside a single `BotActionDef`.
pub fn refactor_action_variable_usages(
    a: &mut BotActionDef,
    old_name: &str,
    new_name: &str,
    new_kind: &str,
) -> usize {
    let from_name = old_name.trim();
    let to_name = new_name.trim();
    if from_name.is_empty() || to_name.is_empty() {
        return 0;
    }
    let target_kind = if new_kind.trim().is_empty() {
        ""
    } else {
        normalize_bot_var_kind(new_kind)
    };
    refactor_sub_actions_vars(
        &mut a.sub_actions,
        "action",
        from_name,
        "action",
        to_name,
        target_kind,
    )
}

fn canonical_refactor_scope(scope: &str) -> &'static str {
    match scope.trim().to_lowercase().as_str() {
        "session" | "global_ephemeral" | "ephemeral" => "session",
        "action" | "local" | "per_action" => "action",
        "user" | "user_persistent" => "user",
        "arg" | "argument" => "arg",
        _ => "global",
    }
}

fn refactor_sub_actions_vars(
    sas: &mut [BotSubActionDef],
    old_scope: &str,
    old_name: &str,
    new_scope: &str,
    new_name: &str,
    new_kind: &str,
) -> usize {
    let mut total = 0;
    for sa in sas {
        total += refactor_sub_action_vars(sa, old_scope, old_name, new_scope, new_name, new_kind);
    }
    total
}

fn is_list_refactor_mode(mode: &str) -> bool {
    matches!(
        mode,
        "list_add_unique" | "list_append" | "list_remove" | "list_clear"
    )
}

fn rewrite_field(
    field: &mut String,
    old_scope: &str,
    old_name: &str,
    new_scope: &str,
    new_name: &str,
) -> usize {
    let (updated, n) = rewrite_template_var_refs(field, old_scope, old_name, new_scope, new_name);
    if n > 0 {
        *field = updated;
    }
    n
}

fn refactor_sub_action_vars(
    sa: &mut BotSubActionDef,
    old_scope: &str,
    old_name: &str,
    new_scope: &str,
    new_name: &str,
    new_kind: &str,
) -> usize {
    let mut refs = 0;
    let name_changed_exact = sa.key.trim() != new_name;
    let scope_changed = old_scope != new_scope;

    // 1. Direct variable steps (set_var, inc_var).
    let mut direct_key_handled = false;
    let kind_lower = sa.kind.trim().to_lowercase();
    if (kind_lower == "set_var" || kind_lower == "inc_var")
        && canonical_refactor_scope(&sa.scope) == old_scope
        && sa.key.trim().eq_ignore_ascii_case(old_name)
    {
        direct_key_handled = true;
        let mut step_updated = false;
        if name_changed_exact {
            sa.key = new_name.to_string();
            step_updated = true;
        }
        if scope_changed {
            match new_scope {
                "session" => sa.scope = "session".to_string(),
                "global" => sa.scope = "global_persistent".to_string(),
                _ => {}
            }
            step_updated = true;
        }
        if kind_lower == "set_var"
            && !new_kind.is_empty()
            && !sa.var_kind.trim().eq_ignore_ascii_case(new_kind)
        {
            sa.var_kind = new_kind.to_string();
            step_updated = true;
            let mode_lower = sa.value_mode.trim().to_lowercase();
            if (new_kind != "list" && is_list_refactor_mode(&mode_lower))
                || (new_kind != "string"
                    && (mode_lower == "regex_extract" || mode_lower == "regex_replace"))
            {
                sa.value_mode.clear();
                sa.regex_pattern.clear();
                sa.regex_output.clear();
            }
        }
        if step_updated {
            refs += 1;
        }
    }

    // 2. SaveVar on http_request and platform_action writes to session scope (+ args).
    if (kind_lower == "http_request" || kind_lower == "platform_action")
        && old_scope == "session"
        && new_scope == "session"
        && sa.save_var.trim().eq_ignore_ascii_case(old_name)
        && sa.save_var.trim() != new_name
    {
        sa.save_var = new_name.to_string();
        refs += 1;
    }

    // 3. Interpolated %token% occurrences across all template-capable fields.
    if scope_changed || old_name != new_name {
        refs += rewrite_field(&mut sa.title, old_scope, old_name, new_scope, new_name);
        refs += rewrite_field(&mut sa.text, old_scope, old_name, new_scope, new_name);
        refs += rewrite_field(&mut sa.sound_path, old_scope, old_name, new_scope, new_name);
        refs += rewrite_field(&mut sa.platform, old_scope, old_name, new_scope, new_name);
        refs += rewrite_field(&mut sa.channel, old_scope, old_name, new_scope, new_name);
        refs += rewrite_field(&mut sa.target, old_scope, old_name, new_scope, new_name);
        refs += rewrite_field(&mut sa.reason, old_scope, old_name, new_scope, new_name);
        refs += rewrite_field(&mut sa.reward_id, old_scope, old_name, new_scope, new_name);
        refs += rewrite_field(
            &mut sa.redemption_id,
            old_scope,
            old_name,
            new_scope,
            new_name,
        );
        refs += rewrite_field(
            &mut sa.channel_category,
            old_scope,
            old_name,
            new_scope,
            new_name,
        );
        for tag in &mut sa.channel_tags {
            refs += rewrite_field(tag, old_scope, old_name, new_scope, new_name);
        }
        if !direct_key_handled {
            refs += rewrite_field(&mut sa.key, old_scope, old_name, new_scope, new_name);
        }
        refs += rewrite_field(&mut sa.value, old_scope, old_name, new_scope, new_name);
        refs += rewrite_field(
            &mut sa.default_value,
            old_scope,
            old_name,
            new_scope,
            new_name,
        );
        refs += rewrite_field(
            &mut sa.regex_output,
            old_scope,
            old_name,
            new_scope,
            new_name,
        );
        refs += rewrite_field(&mut sa.lhs, old_scope, old_name, new_scope, new_name);
        refs += rewrite_field(&mut sa.rhs, old_scope, old_name, new_scope, new_name);
        refs += rewrite_field(
            &mut sa.list_source,
            old_scope,
            old_name,
            new_scope,
            new_name,
        );
        refs += rewrite_field(
            &mut sa.repeat_count,
            old_scope,
            old_name,
            new_scope,
            new_name,
        );
        refs += rewrite_field(&mut sa.delay_expr, old_scope, old_name, new_scope, new_name);
        refs += rewrite_field(&mut sa.url, old_scope, old_name, new_scope, new_name);
        refs += rewrite_field(&mut sa.body, old_scope, old_name, new_scope, new_name);
        for val in sa.headers.values_mut() {
            refs += rewrite_field(val, old_scope, old_name, new_scope, new_name);
        }
        refs += rewrite_field(&mut sa.payload, old_scope, old_name, new_scope, new_name);
        refs += rewrite_field(&mut sa.obs_scene, old_scope, old_name, new_scope, new_name);
        refs += rewrite_field(&mut sa.obs_source, old_scope, old_name, new_scope, new_name);
        refs += rewrite_field(&mut sa.obs_filter, old_scope, old_name, new_scope, new_name);
        refs += rewrite_field(&mut sa.obs_input, old_scope, old_name, new_scope, new_name);
        refs += rewrite_field(
            &mut sa.obs_transition,
            old_scope,
            old_name,
            new_scope,
            new_name,
        );
        refs += rewrite_field(
            &mut sa.obs_request_type,
            old_scope,
            old_name,
            new_scope,
            new_name,
        );
        refs += rewrite_field(
            &mut sa.obs_request_data,
            old_scope,
            old_name,
            new_scope,
            new_name,
        );
        if let Some(dv) = sa.deck_visual.as_mut() {
            refs += rewrite_field(&mut dv.title, old_scope, old_name, new_scope, new_name);
            refs += rewrite_field(&mut dv.subtitle, old_scope, old_name, new_scope, new_name);
            refs += rewrite_field(&mut dv.color, old_scope, old_name, new_scope, new_name);
            refs += rewrite_field(
                &mut dv.background_color,
                old_scope,
                old_name,
                new_scope,
                new_name,
            );
        }
        for (k, v) in &mut sa.params {
            if k.starts_with("__tc_") {
                continue;
            }
            refs += rewrite_field(v, old_scope, old_name, new_scope, new_name);
        }
    }

    // 4. Recurse into child branches.
    refs += refactor_sub_actions_vars(
        &mut sa.then_sub_actions,
        old_scope,
        old_name,
        new_scope,
        new_name,
        new_kind,
    );
    refs += refactor_sub_actions_vars(
        &mut sa.else_sub_actions,
        old_scope,
        old_name,
        new_scope,
        new_name,
        new_kind,
    );
    refs += refactor_sub_actions_vars(
        &mut sa.sub_actions,
        old_scope,
        old_name,
        new_scope,
        new_name,
        new_kind,
    );

    refs
}

fn rewrite_template_var_refs(
    tmpl: &str,
    old_scope: &str,
    old_name: &str,
    new_scope: &str,
    new_name: &str,
) -> (String, usize) {
    if tmpl.is_empty() || !tmpl.contains('%') {
        return (tmpl.to_string(), 0);
    }

    let mut out = String::with_capacity(tmpl.len() + 8);
    let mut count = 0usize;
    let bytes = tmpl.as_bytes();
    let mut i = 0usize;
    while i < bytes.len() {
        if bytes[i] != b'%' {
            // Advance by full UTF-8 char
            let ch = tmpl[i..].chars().next().unwrap();
            out.push(ch);
            i += ch.len_utf8();
            continue;
        }
        let rest = &tmpl[i + 1..];
        let Some(end_rel) = rest.find('%') else {
            out.push_str(&tmpl[i..]);
            break;
        };
        let token = &rest[..end_rel];
        if let Some(rewritten) =
            rewrite_single_var_token(token, old_scope, old_name, new_scope, new_name)
        {
            out.push('%');
            out.push_str(&rewritten);
            out.push('%');
            count += 1;
            i += 1 + end_rel + 1;
            continue;
        }
        // Keep '%' literal and continue scanning so "50% off %global.foo%" behaves like Go Interpolate.
        out.push('%');
        i += 1;
    }

    if count == 0 {
        (tmpl.to_string(), 0)
    } else {
        (out, count)
    }
}

fn rewrite_single_var_token(
    token: &str,
    old_scope: &str,
    old_name: &str,
    new_scope: &str,
    new_name: &str,
) -> Option<String> {
    let trimmed = token.trim();
    if trimmed.is_empty() {
        return None;
    }
    let lower = trimmed.to_lowercase();

    let (matched_prefix, rest) = match old_scope {
        "global" if lower.starts_with("global.") => ("global.", trimmed["global.".len()..].trim()),
        "session" if lower.starts_with("session.") => {
            ("session.", trimmed["session.".len()..].trim())
        }
        "action" if lower.starts_with("action.") => ("action.", trimmed["action.".len()..].trim()),
        "action" if lower.starts_with("local.") => ("local.", trimmed["local.".len()..].trim()),
        _ => return None,
    };
    if rest.is_empty() {
        return None;
    }

    let (base_key, accessor) = split_refactor_key_and_accessor(rest);
    if !base_key.eq_ignore_ascii_case(old_name) {
        return None;
    }

    let target_prefix = match new_scope {
        "global" => "global.",
        "session" => "session.",
        _ => matched_prefix,
    };

    let rewritten = format!("{target_prefix}{new_name}{accessor}");
    if rewritten == trimmed {
        None
    } else {
        Some(rewritten)
    }
}

fn split_refactor_key_and_accessor(key_expr: &str) -> (&str, &str) {
    let trimmed = key_expr.trim();
    if trimmed.is_empty() {
        return ("", "");
    }
    if trimmed.ends_with(']') {
        if let Some(lb) = trimmed.rfind('[') {
            if lb > 0 {
                let idx_str = trimmed[lb + 1..trimmed.len() - 1].trim();
                if let Ok(idx) = idx_str.parse::<i64>() {
                    if idx >= 0 {
                        return (trimmed[..lb].trim(), &trimmed[lb..]);
                    }
                }
            }
        }
    }
    let lower = trimmed.to_lowercase();
    for suf in [".count", ".length", ".join", ".random"] {
        if lower.ends_with(suf) && trimmed.len() > suf.len() {
            let split_at = trimmed.len() - suf.len();
            return (trimmed[..split_at].trim(), &trimmed[split_at..]);
        }
    }
    (trimmed, "")
}
