//! Expands parenthesized comma-separated choice groups in trigger patterns,
//! e.g. `"(activate, switch to) desktop"` -> `["activate desktop", "switch to desktop"]`.
//!
//! Ported from Go package `pkg/phrase`.

#![forbid(unsafe_code)]

use std::collections::HashSet;

/// Caps expansion of a single pattern to prevent combinatorial explosion.
pub const MAX_EXPANDED_PER_PATTERN: usize = 256;

/// Caps total expansion across a pattern list.
pub const MAX_EXPANDED_TOTAL: usize = 2048;

/// Expands a single pattern containing optional parenthesized comma-separated
/// choice groups, e.g. `"(hi, hello) nana"` -> `["hi nana", "hello nana"]`.
///
/// Nested groups and empty choices like `"(, hi, hey) nana"` are supported;
/// unbalanced parentheses safely degrade to literal characters. Results are
/// whitespace-normalized, deduplicated case-insensitively, and capped at
/// [`MAX_EXPANDED_PER_PATTERN`] phrases.
pub fn expand(pattern: &str) -> Vec<String> {
    let trimmed = pattern.trim();
    if trimmed.is_empty() {
        return Vec::new();
    }
    let (raw, _) = parse_seq(trimmed, 0, false);
    if raw.is_empty() {
        return Vec::new();
    }
    let mut out = Vec::with_capacity(raw.len().min(MAX_EXPANDED_PER_PATTERN));
    let mut seen = HashSet::with_capacity(raw.len());
    for candidate in raw {
        let norm = normalize_whitespace(&candidate);
        if norm.is_empty() {
            continue;
        }
        let key = norm.to_lowercase();
        if !seen.insert(key) {
            continue;
        }
        out.push(norm);
        if out.len() >= MAX_EXPANDED_PER_PATTERN {
            break;
        }
    }
    out
}

/// Expands and deduplicates a slice of patterns in order, capping total
/// expanded phrases at [`MAX_EXPANDED_TOTAL`].
pub fn expand_list<S: AsRef<str>>(patterns: &[S]) -> Vec<String> {
    if patterns.is_empty() {
        return Vec::new();
    }
    let mut out = Vec::new();
    let mut seen = HashSet::new();
    for pat in patterns {
        for exp in expand(pat.as_ref()) {
            let key = exp.to_lowercase();
            if !seen.insert(key) {
                continue;
            }
            out.push(exp);
            if out.len() >= MAX_EXPANDED_TOTAL {
                return out;
            }
        }
    }
    out
}

/// Splits `s` on `sep` characters that appear outside any parentheses, for
/// comma-separated alias lists whose entries may contain choice groups.
///
/// Unbalanced parentheses degrade gracefully: an unclosed `'('` treats the
/// rest of the string as nested.
pub fn split_top_level(s: &str, sep: char) -> Vec<&str> {
    let mut parts = Vec::new();
    let mut depth = 0usize;
    let mut start = 0usize;
    for (idx, ch) in s.char_indices() {
        match ch {
            '(' => depth += 1,
            ')' => depth = depth.saturating_sub(1),
            c if c == sep && depth == 0 => {
                parts.push(&s[start..idx]);
                start = idx + ch.len_utf8();
            }
            _ => {}
        }
    }
    parts.push(&s[start..]);
    parts
}

fn normalize_whitespace(s: &str) -> String {
    s.split_whitespace().collect::<Vec<_>>().join(" ")
}

fn parse_seq(s: &str, mut pos: usize, in_group: bool) -> (Vec<String>, usize) {
    let mut cur = vec![String::new()];
    let bytes = s.as_bytes();
    while pos < bytes.len() {
        let b = bytes[pos];
        if in_group && (b == b',' || b == b')') {
            return (cur, pos);
        }
        if b == b'(' {
            if let Some((choices, end_pos)) = parse_group(s, pos + 1) {
                cur = cartesian_append(&cur, &choices, MAX_EXPANDED_PER_PATTERN);
                pos = end_pos + 1;
                continue;
            }
        }
        let Some(ch) = s[pos..].chars().next() else {
            break;
        };
        for item in &mut cur {
            item.push(ch);
        }
        pos += ch.len_utf8();
    }
    (cur, pos)
}

fn parse_group(s: &str, mut pos: usize) -> Option<(Vec<String>, usize)> {
    let bytes = s.as_bytes();
    let mut choices = Vec::new();
    loop {
        let (branch, next_pos) = parse_seq(s, pos, true);
        for item in branch {
            if choices.len() >= MAX_EXPANDED_PER_PATTERN {
                break;
            }
            choices.push(item);
        }
        if next_pos >= bytes.len() {
            // Unbalanced '(' — caller falls back to treating '(' literally.
            return None;
        }
        match bytes[next_pos] {
            b')' => return Some((choices, next_pos)),
            b',' => pos = next_pos + 1,
            _ => return None,
        }
    }
}

fn cartesian_append(prefixes: &[String], suffixes: &[String], cap_limit: usize) -> Vec<String> {
    if prefixes.is_empty() || suffixes.is_empty() || cap_limit == 0 {
        return Vec::new();
    }
    let cap = prefixes.len().saturating_mul(suffixes.len()).min(cap_limit);
    let mut out = Vec::with_capacity(cap);
    for p in prefixes {
        for sf in suffixes {
            let mut combined = String::with_capacity(p.len() + sf.len());
            combined.push_str(p);
            combined.push_str(sf);
            out.push(combined);
            if out.len() >= cap_limit {
                return out;
            }
        }
    }
    out
}

// Go test inventory (`pkg/phrase/expand_test.go`):
// - [x] TestExpand -> expand_tests
// - [x] TestExpandList -> expand_list_tests
// - [x] TestSplitTopLevel -> split_top_level_tests
#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn expand_tests() {
        let cases: Vec<(&str, &str, Vec<&str>)> = vec![
            ("empty", "", vec![]),
            ("blank", "   ", vec![]),
            ("plain", "hello", vec!["hello"]),
            (
                "whitespace normalized",
                "  (hi,  hello)   nana  ",
                vec!["hi nana", "hello nana"],
            ),
            (
                "choice group",
                "(hi, hello) nana",
                vec!["hi nana", "hello nana"],
            ),
            ("nested groups", "(a, (b, c)) d", vec!["a d", "b d", "c d"]),
            (
                "empty choice",
                "(, hi, hey) nana",
                vec!["nana", "hi nana", "hey nana"],
            ),
            ("unbalanced open", "(hi nana", vec!["(hi nana"]),
            ("unbalanced close", "hi) nana", vec!["hi) nana"]),
            (
                "case-insensitive dedupe",
                "(Hi, hi) there",
                vec!["Hi there"],
            ),
            (
                "multiple groups",
                "(turn, switch) (on, off)",
                vec!["turn on", "turn off", "switch on", "switch off"],
            ),
            (
                "nested no-space commas",
                "(hey,ok (thing,thingy))",
                vec!["hey", "ok thing", "ok thingy"],
            ),
            (
                "deep nesting with empty choice",
                "((hey,ok) (thing(,y)))",
                vec!["hey thing", "hey thingy", "ok thing", "ok thingy"],
            ),
        ];

        for (name, pattern, want) in cases {
            let got = expand(pattern);
            assert_eq!(got, want, "case {name}: expand({pattern:?})");
        }

        let huge = "(a,b,c,d)(e,f,g,h)(i,j,k,l)(m,n,o,p)(q,r,s,t)";
        let got_huge = expand(huge);
        assert_eq!(
            got_huge.len(),
            MAX_EXPANDED_PER_PATTERN,
            "expected huge pattern capped at {MAX_EXPANDED_PER_PATTERN}, got {}",
            got_huge.len()
        );
    }

    #[test]
    fn expand_list_tests() {
        let empty: &[&str] = &[];
        assert!(expand_list(empty).is_empty());

        let got = expand_list(&["(hi, hello) nana", "HELLO NANA", "other"]);
        let want = vec!["hi nana", "hello nana", "other"];
        assert_eq!(got, want);

        // Also ensure Vec<String> compiles cleanly via AsRef<str>.
        let owned = vec!["(a, b)".to_string(), "A".to_string()];
        assert_eq!(expand_list(&owned), vec!["a", "b"]);

        let patterns: Vec<String> = (0..10)
            .map(|i| format!("cmd{i} (a,b,c,d,e,f,g,h)(i,j,k,l,m,n,o,p)(q,r,s,t,u,v,w,x)"))
            .collect();
        let got_capped = expand_list(&patterns);
        assert_eq!(
            got_capped.len(),
            MAX_EXPANDED_TOTAL,
            "expected total capped at {MAX_EXPANDED_TOTAL}, got {}",
            got_capped.len()
        );
    }

    #[test]
    fn split_top_level_tests() {
        let cases: Vec<(&str, &str, Vec<&str>)> = vec![
            ("empty", "", vec![""]),
            ("no separator", "hey octo", vec!["hey octo"]),
            ("aliases", "octo, hey octo", vec!["octo", " hey octo"]),
            (
                "groups protected",
                "octo, (hey, ok) buddy",
                vec!["octo", " (hey, ok) buddy"],
            ),
            (
                "nested groups",
                "(hey,ok (thing,thingy)), other",
                vec!["(hey,ok (thing,thingy))", " other"],
            ),
            ("unbalanced open", "a, (b, c", vec!["a", " (b, c"]),
            ("unbalanced close", "a), b", vec!["a)", " b"]),
        ];

        for (name, input, want) in cases {
            let got = split_top_level(input, ',');
            assert_eq!(got, want, "case {name}: split_top_level({input:?})");
        }
    }
}
