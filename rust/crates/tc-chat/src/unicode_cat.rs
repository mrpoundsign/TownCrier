//! Minimal Unicode general category helpers and FNV-1a 32-bit hashing matching Go's stdlib.

/// Computes an FNV-1a 32-bit hash matching Go's `hash/fnv.New32a()`.
pub(crate) fn fnv32a(parts: &[&[u8]]) -> u32 {
    const OFFSET_BASIS: u32 = 2_166_136_261;
    const PRIME: u32 = 16_777_619;
    let mut hash = OFFSET_BASIS;
    for part in parts {
        for &b in *part {
            hash ^= u32::from(b);
            hash = hash.wrapping_mul(PRIME);
        }
    }
    hash
}

/// Reports whether `c` is in Unicode General Category `Mn` (Nonspacing_Mark).
pub(crate) fn is_mn(c: char) -> bool {
    let cp = c as u32;
    matches!(
        cp,
        0x0300..=0x036F
            | 0x0483..=0x0487
            | 0x0591..=0x05BD
            | 0x05BF
            | 0x05C1..=0x05C2
            | 0x05C4..=0x05C5
            | 0x05C7
            | 0x0610..=0x061A
            | 0x064B..=0x065F
            | 0x0670
            | 0x06D6..=0x06DC
            | 0x06DF..=0x06E4
            | 0x06E7..=0x06E8
            | 0x06EA..=0x06ED
            | 0x0711
            | 0x0730..=0x074A
            | 0x07A6..=0x07B0
            | 0x07EB..=0x07F3
            | 0x07FD
            | 0x0816..=0x0819
            | 0x081B..=0x0823
            | 0x0825..=0x0827
            | 0x0829..=0x082D
            | 0x0859..=0x085B
            | 0x0898..=0x089F
            | 0x08CA..=0x08E1
            | 0x08E3..=0x0902
            | 0x093A
            | 0x093C
            | 0x0941..=0x0948
            | 0x094D
            | 0x0951..=0x0957
            | 0x0962..=0x0963
            | 0x0E31
            | 0x0E34..=0x0E3A
            | 0x0E47..=0x0E4E
            | 0x1AB0..=0x1ABD
            | 0x1ABF..=0x1ACE
            | 0x1DC0..=0x1DFF
            | 0x20D0..=0x20DC
            | 0x20E1
            | 0x20E5..=0x20F0
            | 0x302A..=0x302D
            | 0x3099..=0x309A
            | 0xFE00..=0xFE0F
            | 0xFE20..=0xFE2F
            | 0xE0100..=0xE01EF
    )
}

/// Reports whether `c` is in Unicode General Category `Me` (Enclosing_Mark).
pub(crate) fn is_me(c: char) -> bool {
    let cp = c as u32;
    matches!(
        cp,
        0x0488..=0x0489 | 0x1ABE | 0x20DD..=0x20E0 | 0x20E2..=0x20E4 | 0xA670..=0xA672
    )
}

/// Reports whether `c` is in Unicode General Category `Mc` (Spacing_Mark).
pub(crate) fn is_mc(c: char) -> bool {
    let cp = c as u32;
    matches!(
        cp,
        0x0903
            | 0x093B
            | 0x093E..=0x0940
            | 0x0949..=0x094C
            | 0x094E..=0x094F
            | 0x0982..=0x0983
            | 0x09BE..=0x09C0
            | 0x09C7..=0x09C8
            | 0x09CB..=0x09CC
            | 0x09D7
            | 0x0A03
            | 0x0A3E..=0x0A40
            | 0x0A83
            | 0x0ABE..=0x0AC0
            | 0x0AC9
            | 0x0ACB..=0x0ACC
            | 0x0B02..=0x0B03
            | 0x0B3E
            | 0x0B40
            | 0x0B47..=0x0B48
            | 0x0B4B..=0x0B4C
            | 0x0B57
            | 0x0BBE..=0x0BBF
            | 0x0BC1..=0x0BC2
            | 0x0BC6..=0x0BC8
            | 0x0BCA..=0x0BCC
            | 0x0BD7
            | 0x0C01..=0x0C03
            | 0x0C82..=0x0C83
            | 0x0CBE
            | 0x0CC0..=0x0CC4
            | 0x0CC7..=0x0CC8
            | 0x0CCA..=0x0CCB
            | 0x0CD5..=0x0CD6
            | 0x0D02..=0x0D03
            | 0x0D3E..=0x0D40
            | 0x0D46..=0x0D48
            | 0x0D4A..=0x0D4C
            | 0x0D57
            | 0x0D82..=0x0D83
            | 0x0DCF..=0x0DD1
            | 0x0DD8..=0x0DDF
            | 0x0DF2..=0x0DF3
            | 0x302E..=0x302F
    )
}

/// Reports whether `c` is in Unicode General Category `Cf` (Format).
pub(crate) fn is_cf(c: char) -> bool {
    let cp = c as u32;
    matches!(
        cp,
        0x00AD
            | 0x0600..=0x0605
            | 0x061C
            | 0x06DD
            | 0x070F
            | 0x0890..=0x0891
            | 0x08E2
            | 0x180E
            | 0x200B..=0x200F
            | 0x202A..=0x202E
            | 0x2060..=0x2064
            | 0x2066..=0x206F
            | 0xFEFF
            | 0xFFF9..=0xFFFB
            | 0x110BD
            | 0x110CD
            | 0x13430..=0x1343F
            | 0x1BCA0..=0x1BCA3
            | 0x1D173..=0x1D17A
            | 0xE0001
            | 0xE0020..=0xE007F
    )
}

/// Reports whether `c` is Unicode punctuation (approximating Go's `unicode.IsPunct`).
pub(crate) fn is_unicode_punct(c: char) -> bool {
    if c.is_ascii_punctuation() {
        return true;
    }
    let cp = c as u32;
    matches!(
        cp,
        0x00A1
            | 0x00A7
            | 0x00AB
            | 0x00B6..=0x00B7
            | 0x00BB
            | 0x00BF
            | 0x2010..=0x2027
            | 0x2030..=0x205E
            | 0x3001..=0x3003
            | 0x3008..=0x3011
            | 0x3014..=0x301F
            | 0x30FB
            | 0xFE10..=0xFE19
            | 0xFE30..=0xFE52
            | 0xFE54..=0xFE61
            | 0xFE63
            | 0xFE68
            | 0xFE6A..=0xFE6B
            | 0xFF01..=0xFF03
            | 0xFF05..=0xFF0A
            | 0xFF0C..=0xFF0F
            | 0xFF1A..=0xFF1B
            | 0xFF1F..=0xFF20
            | 0xFF3B..=0xFF3D
            | 0xFF3F
            | 0xFF5B
            | 0xFF5D
            | 0xFF5F..=0xFF65
    )
}

/// Reports whether `c` is a Unicode symbol (approximating Go's `unicode.IsSymbol`).
pub(crate) fn is_unicode_symbol(c: char) -> bool {
    if matches!(c, '$' | '+' | '<' | '=' | '>' | '^' | '`' | '|' | '~') {
        return true;
    }
    let cp = c as u32;
    matches!(
        cp,
        0x00A2..=0x00A6
            | 0x00A8..=0x00A9
            | 0x00AC
            | 0x00AE..=0x00B1
            | 0x00B4
            | 0x00B8
            | 0x00D7
            | 0x00F7
            | 0x20A0..=0x20CF
            | 0x2100..=0x214F
            | 0x2190..=0x27BF
            | 0x27C0..=0x2BFF
            | 0x2E80..=0x2FDF
            | 0x3200..=0x33FF
            | 0xFE62
            | 0xFE64..=0xFE66
            | 0xFE69
            | 0xFF04
            | 0xFF0B
            | 0xFF1C..=0xFF1E
            | 0xFF3E
            | 0xFF40
            | 0xFF5C
            | 0xFF5E
            | 0x1F000..=0x1FAFF
    )
}
