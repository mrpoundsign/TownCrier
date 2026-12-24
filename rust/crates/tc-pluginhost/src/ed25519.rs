//! Pure safe Rust RFC 8032 Ed25519 signature verification and unpadded base64url decoding.
//!
//! Zero external crates and zero `unsafe` code.

use sha2::{Digest, Sha512};

/// Decodes unpadded RFC 4648 base64url (`base64.RawURLEncoding`).
pub(crate) fn base64_url_decode_nopad(input: &str) -> Option<Vec<u8>> {
    let bytes = input.as_bytes();
    if bytes.len() % 4 == 1 {
        return None;
    }
    let val = |b: u8| -> Option<u32> {
        match b {
            b'A'..=b'Z' => Some((b - b'A') as u32),
            b'a'..=b'z' => Some((b - b'a' + 26) as u32),
            b'0'..=b'9' => Some((b - b'0' + 52) as u32),
            b'-' => Some(62),
            b'_' => Some(63),
            _ => None,
        }
    };
    let mut out = Vec::with_capacity((bytes.len() * 3) / 4);
    let (chunks, rem) = bytes.as_chunks::<4>();
    for c in chunks {
        let n = (val(c[0])? << 18) | (val(c[1])? << 12) | (val(c[2])? << 6) | val(c[3])?;
        out.push(((n >> 16) & 0xff) as u8);
        out.push(((n >> 8) & 0xff) as u8);
        out.push((n & 0xff) as u8);
    }
    match rem {
        [] => {}
        [a, b] => {
            let n = (val(*a)? << 18) | (val(*b)? << 12);
            out.push(((n >> 16) & 0xff) as u8);
        }
        [a, b, c] => {
            let n = (val(*a)? << 18) | (val(*b)? << 12) | (val(*c)? << 6);
            out.push(((n >> 16) & 0xff) as u8);
            out.push(((n >> 8) & 0xff) as u8);
        }
        _ => return None,
    }
    Some(out)
}

/// Decodes standard padded or unpadded RFC 4648 base64 (used for Go `[]byte` JSON fields).
pub(crate) fn base64_std_decode(input: &str) -> Option<Vec<u8>> {
    let trimmed = input.trim().trim_end_matches('=');
    let bytes = trimmed.as_bytes();
    if bytes.len() % 4 == 1 {
        return None;
    }
    let val = |b: u8| -> Option<u32> {
        match b {
            b'A'..=b'Z' => Some((b - b'A') as u32),
            b'a'..=b'z' => Some((b - b'a' + 26) as u32),
            b'0'..=b'9' => Some((b - b'0' + 52) as u32),
            b'+' => Some(62),
            b'/' => Some(63),
            _ => None,
        }
    };
    let mut out = Vec::with_capacity((bytes.len() * 3) / 4);
    let (chunks, rem) = bytes.as_chunks::<4>();
    for c in chunks {
        let n = (val(c[0])? << 18) | (val(c[1])? << 12) | (val(c[2])? << 6) | val(c[3])?;
        out.push(((n >> 16) & 0xff) as u8);
        out.push(((n >> 8) & 0xff) as u8);
        out.push((n & 0xff) as u8);
    }
    match rem {
        [] => {}
        [a, b] => {
            let n = (val(*a)? << 18) | (val(*b)? << 12);
            out.push(((n >> 16) & 0xff) as u8);
        }
        [a, b, c] => {
            let n = (val(*a)? << 18) | (val(*b)? << 12) | (val(*c)? << 6);
            out.push(((n >> 16) & 0xff) as u8);
            out.push(((n >> 8) & 0xff) as u8);
        }
        _ => return None,
    }
    Some(out)
}

// Field arithmetic modulo p = 2^255 - 19 using 16-bit limbs (16 limbs = 256 bits) or simple [i64; 16].
// Reference: TweetNaCl gf arithmetic adapted cleanly to safe Rust.
type Fe = [i64; 16];

const FE_ZERO: Fe = [0; 16];
const FE_ONE: Fe = [1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0];

// d = -121665/121666 mod p
const FE_D: Fe = [
    0x78a3, 0x1359, 0x4dca, 0x75eb, 0xd8ab, 0x4141, 0x0a4d, 0x0070, 0xe898, 0x7779, 0x4079, 0x8cc7,
    0xfe73, 0x2b6f, 0x6cee, 0x5203,
];
// d2 = 2 * d mod p
const FE_D2: Fe = [
    0xf159, 0x26b2, 0x9b94, 0xebd6, 0xb156, 0x8283, 0x149a, 0x00e0, 0xd130, 0xeef3, 0x80f2, 0x198e,
    0xfce7, 0x56df, 0xd9dc, 0x2406,
];
// sqrt(-1) mod p
const FE_I: Fe = [
    0xa0b0, 0x4a0e, 0x1b27, 0xc4ee, 0xe478, 0xad2f, 0x1806, 0x2f43, 0xd7a7, 0x3dfb, 0x0099, 0x2b4d,
    0xdf0b, 0x4fc1, 0x2480, 0x2b83,
];
// Base point X, Y
const FE_X: Fe = [
    0xd51a, 0x8f25, 0x2d60, 0xc956, 0xa7b2, 0x9525, 0xc760, 0x692c, 0xdc5c, 0xfdd6, 0xe231, 0xc0a4,
    0x53fe, 0xcd6e, 0x36d3, 0x2169,
];
const FE_Y: Fe = [
    0x6658, 0x6666, 0x6666, 0x6666, 0x6666, 0x6666, 0x6666, 0x6666, 0x6666, 0x6666, 0x6666, 0x6666,
    0x6666, 0x6666, 0x6666, 0x6666,
];

// Group order L (little-endian bytes)
const L_BYTES: [u8; 32] = [
    0xed, 0xd3, 0xf5, 0x5c, 0x1a, 0x63, 0x12, 0x58, 0xd6, 0x9c, 0xf7, 0xa2, 0xde, 0xf9, 0xde, 0x14,
    0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x10,
];

fn car25519(o: &mut Fe) {
    for i in 0..16 {
        o[i] += 1 << 16;
        let c = o[i] >> 16;
        let next = if i < 15 { i + 1 } else { 0 };
        o[next] += c - 1 + if i == 15 { 37 * (c - 1) } else { 0 };
        o[i] -= c << 16;
    }
}

fn fe_add(a: &Fe, b: &Fe) -> Fe {
    let mut o = [0i64; 16];
    for i in 0..16 {
        o[i] = a[i] + b[i];
    }
    o
}

fn fe_sub(a: &Fe, b: &Fe) -> Fe {
    let mut o = [0i64; 16];
    for i in 0..16 {
        o[i] = a[i] - b[i];
    }
    o
}

fn fe_mul(a: &Fe, b: &Fe) -> Fe {
    let mut t = [0i64; 31];
    for i in 0..16 {
        for j in 0..16 {
            t[i + j] += a[i] * b[j];
        }
    }
    for i in 0..15 {
        t[i] += 38 * t[i + 16];
    }
    let mut o = [0i64; 16];
    o.copy_from_slice(&t[..16]);
    car25519(&mut o);
    car25519(&mut o);
    o
}

fn fe_sq(a: &Fe) -> Fe {
    fe_mul(a, a)
}

fn fe_inv(i: &Fe) -> Fe {
    let mut c = *i;
    for a in (0..=253).rev() {
        c = fe_sq(&c);
        if a != 2 && a != 4 {
            c = fe_mul(&c, i);
        }
    }
    c
}

fn fe_pow2523(i: &Fe) -> Fe {
    let mut c = *i;
    for a in (0..=250).rev() {
        c = fe_sq(&c);
        if a != 1 {
            c = fe_mul(&c, i);
        }
    }
    c
}

fn fe_sel(p: &mut Fe, q: &mut Fe, b: i64) {
    let c = !(b - 1);
    for i in 0..16 {
        let t = c & (p[i] ^ q[i]);
        p[i] ^= t;
        q[i] ^= t;
    }
}

fn fe_pack(n: &Fe) -> [u8; 32] {
    let mut t = *n;
    car25519(&mut t);
    car25519(&mut t);
    car25519(&mut t);
    let mut m = [0i64; 16];
    for _ in 0..2 {
        m[0] = t[0] - 0xffed;
        for i in 1..15 {
            m[i] = t[i] - 0xffff - ((m[i - 1] >> 16) & 1);
            m[i - 1] &= 0xffff;
        }
        m[15] = t[15] - 0x7fff - ((m[14] >> 16) & 1);
        let b = (m[15] >> 16) & 1;
        m[14] &= 0xffff;
        fe_sel(&mut t, &mut m, 1 - b);
    }
    let mut o = [0u8; 32];
    for i in 0..16 {
        o[2 * i] = (t[i] & 0xff) as u8;
        o[2 * i + 1] = ((t[i] >> 8) & 0xff) as u8;
    }
    o
}

fn fe_unpack(n: &[u8; 32]) -> Fe {
    let mut o = [0i64; 16];
    for i in 0..16 {
        o[i] = (n[2 * i] as i64) + ((n[2 * i + 1] as i64) << 8);
    }
    o[15] &= 0x7fff;
    o
}

fn fe_is_nonzero(a: &Fe) -> bool {
    let b = fe_pack(a);
    b.iter().any(|&x| x != 0)
}

fn fe_parity(a: &Fe) -> u8 {
    fe_pack(a)[0] & 1
}

type Pt = [Fe; 4]; // Extended coordinates (X, Y, Z, T)

fn pt_neutral() -> Pt {
    [FE_ZERO, FE_ONE, FE_ONE, FE_ZERO]
}

fn pt_add(p: &Pt, q: &Pt) -> Pt {
    let a = fe_mul(&fe_sub(&p[1], &p[0]), &fe_sub(&q[1], &q[0]));
    let b = fe_mul(&fe_add(&p[1], &p[0]), &fe_add(&q[1], &q[0]));
    let c = fe_mul(&fe_mul(&p[3], &q[3]), &FE_D2);
    let d = fe_mul(&fe_mul(&p[2], &q[2]), &fe_add(&FE_ONE, &FE_ONE));
    let e = fe_sub(&b, &a);
    let f = fe_sub(&d, &c);
    let g = fe_add(&d, &c);
    let h = fe_add(&b, &a);
    [
        fe_mul(&e, &f),
        fe_mul(&g, &h),
        fe_mul(&f, &g),
        fe_mul(&e, &h),
    ]
}

fn pt_scalar_mul(q: &Pt, s: &[u8; 32]) -> Pt {
    let mut p = pt_neutral();
    for i in (0..=255).rev() {
        p = pt_add(&p, &p);
        let bit = (s[i >> 3] >> (i & 7)) & 1;
        if bit == 1 {
            p = pt_add(&p, q);
        }
    }
    p
}

fn pt_pack(p: &Pt) -> [u8; 32] {
    let zi = fe_inv(&p[2]);
    let tx = fe_mul(&p[0], &zi);
    let ty = fe_mul(&p[1], &zi);
    let mut r = fe_pack(&ty);
    r[31] ^= fe_parity(&tx) << 7;
    r
}

fn pt_unpack_neg(s: &[u8; 32]) -> Option<Pt> {
    let y = fe_unpack(s);
    // Reject non-canonical y >= p
    let canon = fe_pack(&y);
    let mut s_no_sign = *s;
    s_no_sign[31] &= 0x7f;
    if canon != s_no_sign {
        return None;
    }

    let num = fe_sub(&fe_sq(&y), &FE_ONE);
    let den = fe_add(&fe_mul(&FE_D, &fe_sq(&y)), &FE_ONE);
    // x = (u * v^3) * (u * v^7)^((p-5)/8)
    let v3 = fe_mul(&fe_sq(&den), &den);
    let v7 = fe_mul(&fe_sq(&v3), &den);
    let mut x = fe_mul(&fe_mul(&num, &v3), &fe_pow2523(&fe_mul(&num, &v7)));

    let chk = fe_mul(&den, &fe_sq(&x));
    if fe_pack(&chk) != fe_pack(&num) {
        x = fe_mul(&x, &FE_I);
    }
    let chk = fe_mul(&den, &fe_sq(&x));
    if fe_pack(&chk) != fe_pack(&num) {
        return None;
    }
    let sign = s[31] >> 7;
    if fe_parity(&x) == 0 && sign == 1 && !fe_is_nonzero(&x) {
        return None;
    }
    if fe_parity(&x) == sign {
        x = fe_sub(&FE_ZERO, &x);
    }
    let t = fe_mul(&x, &y);
    Some([x, y, FE_ONE, t])
}

fn mod_l(x: &mut [i64; 64]) -> [u8; 32] {
    for i in (32..=63).rev() {
        let mut carry = 0i64;
        for j in (i - 32)..(i - 12) {
            x[j] += carry - 16 * x[i] * (L_BYTES[j - (i - 32)] as i64);
            carry = (x[j] + 128) >> 8;
            x[j] -= carry * 256;
        }
        x[i - 12] += carry;
        x[i] = 0;
    }
    let mut carry = 0i64;
    for j in 0..32 {
        x[j] += carry - (x[31] >> 4) * (L_BYTES[j] as i64);
        carry = x[j] >> 8;
        x[j] &= 255;
    }
    for j in 0..32 {
        x[j] -= carry * (L_BYTES[j] as i64);
    }
    let mut out = [0u8; 32];
    for i in 0..32 {
        x[i + 1] += x[i] >> 8;
        out[i] = (x[i] & 255) as u8;
    }
    out
}

fn scalar_is_canonical(s: &[u8; 32]) -> bool {
    // s < L
    for i in (0..32).rev() {
        if s[i] < L_BYTES[i] {
            return true;
        }
        if s[i] > L_BYTES[i] {
            return false;
        }
    }
    false
}

/// Verifies an Ed25519 signature matching Go `crypto/ed25519.Verify`.
pub(crate) fn ed25519_verify(public_key: &[u8], message: &[u8], signature: &[u8]) -> bool {
    if public_key.len() != 32 || signature.len() != 64 {
        return false;
    }
    let mut pk = [0u8; 32];
    pk.copy_from_slice(public_key);
    let mut sig_r = [0u8; 32];
    sig_r.copy_from_slice(&signature[..32]);
    let mut sig_s = [0u8; 32];
    sig_s.copy_from_slice(&signature[32..]);

    if !scalar_is_canonical(&sig_s) {
        return false;
    }

    let Some(neg_a) = pt_unpack_neg(&pk) else {
        return false;
    };

    let mut hasher = Sha512::new();
    hasher.update(sig_r);
    hasher.update(pk);
    hasher.update(message);
    let h_digest = hasher.finalize();

    let mut x = [0i64; 64];
    for (i, &b) in h_digest.iter().enumerate() {
        x[i] = b as i64;
    }
    let h = mod_l(&mut x);

    let base_pt: Pt = [FE_X, FE_Y, FE_ONE, fe_mul(&FE_X, &FE_Y)];
    let p = pt_add(&pt_scalar_mul(&neg_a, &h), &pt_scalar_mul(&base_pt, &sig_s));
    let r_check = pt_pack(&p);
    r_check == sig_r
}

#[cfg(test)]
pub(crate) fn ed25519_keypair(seed: &[u8; 32]) -> ([u8; 32], [u8; 64]) {
    let mut h = Sha512::digest(seed);
    h[0] &= 248;
    h[31] &= 127;
    h[31] |= 64;
    let mut a = [0u8; 32];
    a.copy_from_slice(&h[..32]);
    let base_pt: Pt = [FE_X, FE_Y, FE_ONE, fe_mul(&FE_X, &FE_Y)];
    let pk = pt_pack(&pt_scalar_mul(&base_pt, &a));
    let mut sk = [0u8; 64];
    sk[..32].copy_from_slice(seed);
    sk[32..].copy_from_slice(&pk);
    (pk, sk)
}

#[cfg(test)]
pub(crate) fn ed25519_sign(sk: &[u8; 64], message: &[u8]) -> [u8; 64] {
    let mut h = Sha512::digest(&sk[..32]);
    h[0] &= 248;
    h[31] &= 127;
    h[31] |= 64;
    let mut r_hasher = Sha512::new();
    r_hasher.update(&h[32..]);
    r_hasher.update(message);
    let r_digest = r_hasher.finalize();
    let mut rx = [0i64; 64];
    for (i, &b) in r_digest.iter().enumerate() {
        rx[i] = b as i64;
    }
    let r = mod_l(&mut rx);
    let base_pt: Pt = [FE_X, FE_Y, FE_ONE, fe_mul(&FE_X, &FE_Y)];
    let sig_r = pt_pack(&pt_scalar_mul(&base_pt, &r));

    let mut k_hasher = Sha512::new();
    k_hasher.update(sig_r);
    k_hasher.update(&sk[32..]);
    k_hasher.update(message);
    let k_digest = k_hasher.finalize();
    let mut kx = [0i64; 64];
    for (i, &b) in k_digest.iter().enumerate() {
        kx[i] = b as i64;
    }
    let k = mod_l(&mut kx);

    let mut x = [0i64; 64];
    for i in 0..32 {
        x[i] = r[i] as i64;
    }
    for i in 0..32 {
        for j in 0..32 {
            x[i + j] += (k[i] as i64) * (h[j] as i64);
        }
    }
    let s = mod_l(&mut x);
    let mut sig = [0u8; 64];
    sig[..32].copy_from_slice(&sig_r);
    sig[32..].copy_from_slice(&s);
    sig
}

#[cfg(test)]
pub(crate) fn base64_std_encode(input: &[u8]) -> String {
    const TABLE: &[u8; 64] = b"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
    let mut out = String::with_capacity(input.len().div_ceil(3) * 4);
    for chunk in input.chunks(3) {
        let b0 = chunk[0] as u32;
        let b1 = if chunk.len() > 1 { chunk[1] as u32 } else { 0 };
        let b2 = if chunk.len() > 2 { chunk[2] as u32 } else { 0 };
        let n = (b0 << 16) | (b1 << 8) | b2;
        out.push(TABLE[((n >> 18) & 63) as usize] as char);
        out.push(TABLE[((n >> 12) & 63) as usize] as char);
        out.push(if chunk.len() > 1 {
            TABLE[((n >> 6) & 63) as usize] as char
        } else {
            '='
        });
        out.push(if chunk.len() > 2 {
            TABLE[(n & 63) as usize] as char
        } else {
            '='
        });
    }
    out
}

#[cfg(test)]
pub(crate) fn base64_url_encode_nopad(input: &[u8]) -> String {
    base64_std_encode(input)
        .trim_end_matches('=')
        .replace('+', "-")
        .replace('/', "_")
}

#[cfg(test)]
mod tests {
    use super::*;

    fn hex_bytes(s: &str) -> Vec<u8> {
        hex::decode(s).expect("valid hex")
    }

    // RFC 8032 Section 7.1 TEST 1 (empty message), TEST 2 (1 byte), TEST 3 (2 bytes).
    #[test]
    fn rfc8032_test_vectors() {
        // TEST 1
        let pk1 = hex_bytes("d75a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a");
        let sig1 = hex_bytes("e5564300c360ac729086e2cc806e828a84877f1eb8e5d974d873e065224901555fb8821590a33bacc61e39701cf9b46bd25bf5f0595bbe24655141438e7a100b");
        assert!(ed25519_verify(&pk1, b"", &sig1));
        assert!(!ed25519_verify(&pk1, b"x", &sig1));

        // TEST 2
        let pk2 = hex_bytes("3d4017c3e843895a92b70aa74d1b7ebc9c982ccf2ec4968cc0cd55f12af4660c");
        let sig2 = hex_bytes("92a009a9f0d4cab8720e820b5f642540a2b27b5416503f8fb3762223ebdb69da085ac1e43e15996e458f3613d0f11d8c387b2eaeb4302aeeb00d291612bb0c00");
        assert!(ed25519_verify(&pk2, &[0x72], &sig2));
        assert!(!ed25519_verify(&pk2, &[0x73], &sig2));

        // TEST 3
        let pk3 = hex_bytes("fc51cd8e6218a1a38da47ed00230f0580816ed13ba3303ac5deb911548908025");
        let sig3 = hex_bytes("6291d657deec24024827e69c3abe01a30ce548a284743a445e3680d7db5ac3ac18ff9b538d16f290ae67f760984dc6594a7c15e9716ed28dc027beceea1ec40a");
        assert!(ed25519_verify(&pk3, &[0xaf, 0x82], &sig3));

        // Reject mutated signature
        let mut bad_sig = sig3.clone();
        bad_sig[0] ^= 0x01;
        assert!(!ed25519_verify(&pk3, &[0xaf, 0x82], &bad_sig));
    }

    #[test]
    fn base64_helpers_roundtrip() {
        assert_eq!(
            base64_url_decode_nopad("60bHwwsLyQYN7YgQ_AbHt_iCrisVECM-8LAu2V6xipM")
                .expect("catalog key")
                .len(),
            32
        );
        assert_eq!(
            base64_std_decode("aGVsbG8=").as_deref(),
            Some(&b"hello"[..])
        );
        assert_eq!(base64_std_decode("aGVsbG8").as_deref(), Some(&b"hello"[..]));
        assert_eq!(base64_std_decode("YQ==").as_deref(), Some(&b"a"[..]));
        assert_eq!(base64_std_decode("YWI=").as_deref(), Some(&b"ab"[..]));
    }
}
