//! Username naturalization for cleaner TTS pronunciation.
//!
//! Ported from Go `pkg/chat/naturalize.go`.

use once_cell::sync::Lazy;
use regex::Regex;

static X_WRAPPER_REGEX: Lazy<Regex> = Lazy::new(|| {
    Regex::new(r"(?i)^x{2,}[_\-.]*([a-z0-9\p{L}].+?)[_\-.]*x{2,}$").expect("x_wrapper_regex")
});

static SINGLE_X_SEP_WRAPPER_REGEX: Lazy<Regex> = Lazy::new(|| {
    Regex::new(r"(?i)^x[_\-.]+([a-z0-9\p{L}].+?)[_\-.]+x$").expect("single_x_sep_wrapper_regex")
});

static PREFIX_TAG_REGEX: Lazy<Regex> =
    Lazy::new(|| Regex::new(r"(?i)^(?:ttv|tv|yt|live)[_\-.]+(.+)$").expect("prefix_tag_regex"));

static SUFFIX_TAG_REGEX: Lazy<Regex> =
    Lazy::new(|| Regex::new(r"(?i)^(.+?)[_\-.]+(?:ttv|tv|yt|live)$").expect("suffix_tag_regex"));

static ATTACHED_TTV_PREFIX_REGEX: Lazy<Regex> =
    Lazy::new(|| Regex::new(r"^TTV([A-Z][a-zA-Z0-9].*)$").expect("attached_ttv_prefix_regex"));

static ATTACHED_TTV_SUFFIX_REGEX: Lazy<Regex> =
    Lazy::new(|| Regex::new(r"^([a-zA-Z0-9]{3,}?)TTV$").expect("attached_ttv_suffix_regex"));

static YT_AUTO_HANDLE_SUFFIX_REGEX: Lazy<Regex> =
    Lazy::new(|| Regex::new(r"^(.+?)-([a-z0-9]{3,4})$").expect("yt_auto_handle_suffix_regex"));

static SEPARATOR_SPLIT_REGEX: Lazy<Regex> =
    Lazy::new(|| Regex::new(r"[_\-.\s]+").expect("separator_split_regex"));

static ALL_DIGITS_REGEX: Lazy<Regex> =
    Lazy::new(|| Regex::new(r"^\d+$").expect("all_digits_regex"));

fn trim_edge_chars<'a>(s: &'a str, chars: &[char]) -> &'a str {
    s.trim_matches(|c| chars.contains(&c))
}

/// Cleans and splits a raw platform username or display name into natural spoken words.
///
/// Strips decorative wrappers (`xX_..._Xx`), streaming tags (`_TV`, `_TTV`, `_YT`, `_Live`),
/// trailing 3+ digit discriminators (`Player9482` -> `Player`), YouTube auto-generated
/// `-x8u` handle suffixes, translates internal leet-speak (`Sn1per` -> `Sniper`), and splits
/// `snake_case`, `kebab-case`, and `CamelCase` boundaries.
pub fn naturalize_username(username: &str) -> String {
    let orig = username.trim().trim_start_matches('@');
    if orig.is_empty() {
        return String::new();
    }

    let mut s = trim_edge_chars(orig, &['_', '-', '.', '~', '|', ' ']).to_string();
    if s.is_empty() {
        return orig.to_string();
    }

    // 1. Strip decorative xX_..._Xx or x_..._x wrappers
    if let Some(caps) = X_WRAPPER_REGEX.captures(&s) {
        let inner = trim_edge_chars(&caps[1], &['_', '-', '.', ' ']);
        if !inner.is_empty() {
            s = inner.to_string();
        }
    } else if let Some(caps) = SINGLE_X_SEP_WRAPPER_REGEX.captures(&s) {
        let inner = trim_edge_chars(&caps[1], &['_', '-', '.', ' ']);
        if !inner.is_empty() {
            s = inner.to_string();
        }
    }

    // 2. Strip streaming prefix/suffix tags (_TV, _TTV, _YT, _Live)
    loop {
        let mut changed = false;
        for re in [
            &*SUFFIX_TAG_REGEX,
            &*PREFIX_TAG_REGEX,
            &*ATTACHED_TTV_SUFFIX_REGEX,
            &*ATTACHED_TTV_PREFIX_REGEX,
        ] {
            if let Some(caps) = re.captures(&s) {
                let inner = trim_edge_chars(&caps[1], &['_', '-', '.', ' ']);
                if !inner.is_empty() {
                    s = inner.to_string();
                    changed = true;
                }
            }
        }
        if !changed {
            break;
        }
    }

    // 2b. Strip YouTube auto-generated "-x8u" style 3-4 char mixed letter+digit suffix
    if let Some(caps) = YT_AUTO_HANDLE_SUFFIX_REGEX.captures(&s) {
        let core = trim_edge_chars(&caps[1], &['_', '-', '.', ' ']);
        let suf = &caps[2];
        if !core.is_empty() && contains_letter(core) && contains_letter(suf) && contains_digit(suf)
        {
            s = core.to_string();
        }
    }

    // 3. Split on separators (snake_case, kebab-case, dot.case)
    let mut tokens: Vec<&str> = SEPARATOR_SPLIT_REGEX
        .split(&s)
        .filter(|tok| !tok.is_empty())
        .collect();
    if tokens.is_empty() {
        return orig.to_string();
    }

    // Drop trailing standalone 3+ digit discriminator token when earlier tokens contain letters
    if tokens.len() > 1
        && tokens.last().is_some_and(|last| {
            last.len() >= 3
                && ALL_DIGITS_REGEX.is_match(last)
                && tokens[..tokens.len() - 1]
                    .iter()
                    .any(|t| contains_letter(t))
        })
    {
        tokens.pop();
    }

    // 4. Process each token
    let mut words = Vec::new();
    let last_idx = tokens.len().saturating_sub(1);
    for (i, tok) in tokens.iter().enumerate() {
        let t = if i == last_idx {
            strip_trailing_discriminator(tok)
        } else {
            tok.to_string()
        };
        let t = translate_internal_leet(&t);
        for w in split_camel_and_digits(&t) {
            if !w.is_empty() {
                words.push(w);
            }
        }
    }

    if words.is_empty() {
        return orig.to_string();
    }
    words.join(" ")
}

fn contains_letter(s: &str) -> bool {
    s.chars().any(char::is_alphabetic)
}

fn contains_digit(s: &str) -> bool {
    s.chars().any(char::is_numeric)
}

/// Removes 3+ trailing ASCII digits from a token when preceded by at least 2 characters
/// containing at least one letter (e.g. `"Player9482"` -> `"Player"`, while `"12345"` -> `"12345"`).
pub(crate) fn strip_trailing_discriminator(tok: &str) -> String {
    let chars: Vec<char> = tok.chars().collect();
    let n = chars.len();
    let mut digit_start = n;
    while digit_start > 0 && chars[digit_start - 1].is_ascii_digit() {
        digit_start -= 1;
    }
    let trailing_digits = n - digit_start;
    if trailing_digits >= 3 && digit_start >= 2 {
        let prefix: String = chars[..digit_start].iter().collect();
        if contains_letter(&prefix) {
            return prefix;
        }
    }
    tok.to_string()
}

fn leet_char(c: char, upper: bool) -> Option<char> {
    let mapped = match c {
        '0' => 'o',
        '1' => 'i',
        '3' => 'e',
        '4' => 'a',
        '5' => 's',
        '7' => 't',
        _ => return None,
    };
    if upper {
        mapped.to_uppercase().next()
    } else {
        Some(mapped)
    }
}

/// Converts sequences of 1-2 leet digits (`0`, `1`, `3`, `4`, `5`, `7`) flanked on both sides
/// by ASCII letters (e.g. `"Sn1per"` -> `"Sniper"`, `"L33t"` -> `"Leet"`).
fn translate_internal_leet(tok: &str) -> String {
    let mut chars: Vec<char> = tok.chars().collect();
    let n = chars.len();
    if n < 3 {
        return tok.to_string();
    }

    let mut i = 1;
    while i < n - 1 {
        if leet_char(chars[i], false).is_none() {
            i += 1;
            continue;
        }
        let start = i;
        let mut end = i;
        while end < n && end - start <= 2 && leet_char(chars[end], false).is_some() {
            end += 1;
        }
        let run_len = end - start;
        if (1..=2).contains(&run_len)
            && start > 0
            && end < n
            && chars[start - 1].is_ascii_alphabetic()
            && chars[end].is_ascii_alphabetic()
        {
            let upper = chars[start - 1].is_uppercase() && chars[end].is_uppercase();
            for ch in &mut chars[start..end] {
                if let Some(mapped) = leet_char(*ch, upper) {
                    *ch = mapped;
                }
            }
        }
        i = end;
    }

    chars.into_iter().collect()
}

/// Splits a token on CamelCase boundaries (`"DarkKnight"` -> `["Dark", "Knight"]`,
/// `"TTSPlayer"` -> `["TTS", "Player"]`) and letter-to-digit boundaries (`"Knight99"` -> `["Knight", "99"]`).
pub(crate) fn split_camel_and_digits(tok: &str) -> Vec<String> {
    let chars: Vec<char> = tok.chars().collect();
    if chars.is_empty() {
        return Vec::new();
    }
    if chars.len() <= 2 {
        return vec![tok.to_string()];
    }

    let mut out = Vec::new();
    let mut start = 0;
    for i in 1..chars.len() {
        let prev = chars[i - 1];
        let curr = chars[i];
        let next = chars.get(i + 1).copied();

        let split = (prev.is_lowercase() && curr.is_uppercase())
            || (prev.is_uppercase() && curr.is_uppercase() && next.is_some_and(char::is_lowercase))
            || (prev.is_alphabetic() && curr.is_numeric())
            || (prev.is_numeric() && curr.is_alphabetic());

        if split {
            out.push(chars[start..i].iter().collect());
            start = i;
        }
    }
    out.push(chars[start..].iter().collect());
    out
}
