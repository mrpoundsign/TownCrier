//! Inline Streamer.bot-style `$math(...)$` expression evaluator.
//!
//! Ported from Go `internal/bot/math.go`.

const MATH_PREFIX: &str = "$math(";
const MAX_MATH_DEPTH: usize = 32;
const MAX_ROUND_DECIMAL: usize = 12;

/// Reports whether `s` may contain a `$math(...)$` expression.
pub(crate) fn contains_math_expr(s: &str) -> bool {
    s.len() > MATH_PREFIX.len() && s.to_ascii_lowercase().contains(MATH_PREFIX)
}

/// Evaluates inline `$math(...)$` expressions inside `input`.
/// Any malformed or unresolvable expression is left intact.
pub(crate) fn eval_math_expressions(input: &str) -> String {
    if !contains_math_expr(input) {
        return input.to_string();
    }

    let lower = input.to_ascii_lowercase();
    let mut out = String::with_capacity(input.len());
    let mut i = 0usize;

    while i < input.len() {
        let Some(rel) = lower[i..].find(MATH_PREFIX) else {
            out.push_str(&input[i..]);
            break;
        };
        let start = i + rel;
        out.push_str(&input[i..start]);

        let expr_start = start + MATH_PREFIX.len();
        let Some(end_paren) = find_closing_math_token(input, expr_start) else {
            out.push_str(&input[start..expr_start]);
            i = expr_start;
            continue;
        };

        let expr = &input[expr_start..end_paren];
        match eval_math_expr(expr) {
            Ok(val) => out.push_str(&format_math_result(val)),
            Err(_) => out.push_str(&input[start..end_paren + 2]),
        }
        i = end_paren + 2;
    }

    out
}

fn find_closing_math_token(s: &str, expr_start: usize) -> Option<usize> {
    let bytes = s.as_bytes();
    let mut depth = 1usize;
    let mut j = expr_start;
    while j < bytes.len() {
        match bytes[j] {
            b'(' => depth += 1,
            b')' => {
                depth -= 1;
                if depth == 0 {
                    if j + 1 < bytes.len() && bytes[j + 1] == b'$' {
                        return Some(j);
                    }
                    return None;
                }
            }
            _ => {}
        }
        j += 1;
    }
    None
}

fn format_math_result(v: f64) -> String {
    if v == 0.0 {
        return "0".to_string();
    }
    // Format compactly without trailing zeros or scientific notation for normal ranges.
    let s = format!("{v}");
    s
}

struct MathParser<'a> {
    src: &'a [u8],
    pos: usize,
    depth: usize,
}

fn eval_math_expr(expr: &str) -> Result<f64, String> {
    let mut p = MathParser {
        src: expr.as_bytes(),
        pos: 0,
        depth: 0,
    };
    let val = p.parse_add_sub()?;
    p.skip_space();
    if p.pos < p.src.len() {
        return Err(format!(
            "unexpected trailing token {:?}",
            String::from_utf8_lossy(&p.src[p.pos..])
        ));
    }
    if !val.is_finite() {
        return Err("non-finite math result".to_string());
    }
    Ok(val)
}

impl MathParser<'_> {
    fn skip_space(&mut self) {
        while self.pos < self.src.len() && self.src[self.pos].is_ascii_whitespace() {
            self.pos += 1;
        }
    }

    fn enter(&mut self) -> Result<(), String> {
        self.depth += 1;
        if self.depth > MAX_MATH_DEPTH {
            return Err("expression nesting too deep".to_string());
        }
        Ok(())
    }

    fn leave(&mut self) {
        self.depth = self.depth.saturating_sub(1);
    }

    fn parse_add_sub(&mut self) -> Result<f64, String> {
        self.enter()?;
        let res = (|| {
            let mut left = self.parse_mul_div()?;
            loop {
                self.skip_space();
                if self.pos >= self.src.len() {
                    break;
                }
                let op = self.src[self.pos];
                if op != b'+' && op != b'-' {
                    break;
                }
                self.pos += 1;
                let right = self.parse_mul_div()?;
                if op == b'+' {
                    left += right;
                } else {
                    left -= right;
                }
            }
            Ok(left)
        })();
        self.leave();
        res
    }

    fn parse_mul_div(&mut self) -> Result<f64, String> {
        let mut left = self.parse_power()?;
        loop {
            self.skip_space();
            if self.pos >= self.src.len() {
                break;
            }
            let op = self.src[self.pos];
            if !matches!(op, b'*' | b'/' | b'%' | b'#') {
                break;
            }
            self.pos += 1;
            let right = self.parse_power()?;
            match op {
                b'*' => left *= right,
                b'/' => {
                    if right == 0.0 {
                        return Err("division by zero".to_string());
                    }
                    left /= right;
                }
                b'%' | b'#' => {
                    if right == 0.0 {
                        return Err("modulo by zero".to_string());
                    }
                    left %= right;
                }
                _ => unreachable!(),
            }
        }
        Ok(left)
    }

    fn parse_power(&mut self) -> Result<f64, String> {
        let base = self.parse_unary()?;
        self.skip_space();
        if self.pos < self.src.len() && self.src[self.pos] == b'^' {
            self.pos += 1;
            let exp = self.parse_power()?;
            return Ok(base.powf(exp));
        }
        Ok(base)
    }

    fn parse_unary(&mut self) -> Result<f64, String> {
        self.enter()?;
        let res = (|| {
            self.skip_space();
            if self.pos < self.src.len() {
                match self.src[self.pos] {
                    b'+' => {
                        self.pos += 1;
                        return self.parse_unary();
                    }
                    b'-' => {
                        self.pos += 1;
                        return self.parse_unary().map(|v| -v);
                    }
                    _ => {}
                }
            }
            self.parse_primary()
        })();
        self.leave();
        res
    }

    fn parse_primary(&mut self) -> Result<f64, String> {
        self.skip_space();
        if self.pos >= self.src.len() {
            return Err("unexpected end of math expression".to_string());
        }
        let ch = self.src[self.pos];
        if ch == b'(' {
            self.pos += 1;
            let val = self.parse_add_sub()?;
            self.skip_space();
            if self.pos >= self.src.len() || self.src[self.pos] != b')' {
                return Err("missing closing parenthesis".to_string());
            }
            self.pos += 1;
            return Ok(val);
        }
        if is_ident_start(ch) {
            return self.parse_func_call();
        }
        self.parse_number()
    }

    fn parse_func_call(&mut self) -> Result<f64, String> {
        let start = self.pos;
        while self.pos < self.src.len()
            && (is_ident_start(self.src[self.pos]) || self.src[self.pos].is_ascii_digit())
        {
            self.pos += 1;
        }
        let name = String::from_utf8_lossy(&self.src[start..self.pos]).to_ascii_lowercase();
        self.skip_space();
        if self.pos >= self.src.len() || self.src[self.pos] != b'(' {
            return Err(format!("unknown identifier {name:?}"));
        }
        self.pos += 1;

        let mut args = Vec::new();
        self.skip_space();
        if self.pos < self.src.len() && self.src[self.pos] != b')' {
            loop {
                args.push(self.parse_add_sub()?);
                self.skip_space();
                if self.pos >= self.src.len() {
                    return Err("unterminated function arguments".to_string());
                }
                match self.src[self.pos] {
                    b',' => self.pos += 1,
                    b')' => break,
                    other => {
                        return Err(format!(
                            "unexpected character {:?} in function call",
                            other as char
                        ));
                    }
                }
            }
        }
        if self.pos >= self.src.len() || self.src[self.pos] != b')' {
            return Err("missing ')' in function call".to_string());
        }
        self.pos += 1;
        eval_math_function(&name, &args)
    }

    fn parse_number(&mut self) -> Result<f64, String> {
        let start = self.pos;
        let mut has_digit = false;
        let mut has_dot = false;
        while self.pos < self.src.len() {
            let ch = self.src[self.pos];
            if ch.is_ascii_digit() {
                has_digit = true;
                self.pos += 1;
            } else if ch == b'.' && !has_dot {
                has_dot = true;
                self.pos += 1;
            } else {
                break;
            }
        }
        if !has_digit {
            return Err(format!(
                "expected number at {:?}",
                String::from_utf8_lossy(&self.src[start..])
            ));
        }
        let s = std::str::from_utf8(&self.src[start..self.pos]).map_err(|e| e.to_string())?;
        s.parse::<f64>().map_err(|e| e.to_string())
    }
}

fn eval_math_function(name: &str, args: &[f64]) -> Result<f64, String> {
    match name {
        "round" => {
            if args.is_empty() || args.len() > 2 {
                return Err("round expects 1 or 2 arguments".to_string());
            }
            let decimals = if args.len() == 2 {
                let d = args[1].trunc() as isize;
                d.clamp(0, MAX_ROUND_DECIMAL as isize) as i32
            } else {
                0
            };
            let scale = 10f64.powi(decimals);
            Ok((args[0] * scale).round() / scale)
        }
        "floor" => {
            if args.len() != 1 {
                return Err("floor expects 1 argument".to_string());
            }
            Ok(args[0].floor())
        }
        "ceil" => {
            if args.len() != 1 {
                return Err("ceil expects 1 argument".to_string());
            }
            Ok(args[0].ceil())
        }
        "abs" => {
            if args.len() != 1 {
                return Err("abs expects 1 argument".to_string());
            }
            Ok(args[0].abs())
        }
        "sqrt" => {
            if args.len() != 1 || args[0] < 0.0 {
                return Err("sqrt expects 1 non-negative argument".to_string());
            }
            Ok(args[0].sqrt())
        }
        "min" => args
            .iter()
            .copied()
            .reduce(f64::min)
            .ok_or_else(|| "min expects at least 1 argument".to_string()),
        "max" => args
            .iter()
            .copied()
            .reduce(f64::max)
            .ok_or_else(|| "max expects at least 1 argument".to_string()),
        "pow" => {
            if args.len() != 2 {
                return Err("pow expects 2 arguments".to_string());
            }
            Ok(args[0].powf(args[1]))
        }
        _ => Err(format!("unknown math function {name:?}")),
    }
}

fn is_ident_start(ch: u8) -> bool {
    ch.is_ascii_alphabetic() || ch == b'_'
}
