package bot

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

const (
	mathPrefix      = "$math("
	maxMathDepth    = 32
	maxRoundDecimal = 12
)

func hasASCIIFoldPrefix(s, lowerPrefix string) bool {
	if len(s) < len(lowerPrefix) {
		return false
	}
	for i := 0; i < len(lowerPrefix); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lowerPrefix[i] {
			return false
		}
	}
	return true
}

func indexMathPrefix(s string) int {
	off := 0
	for off <= len(s)-len(mathPrefix) {
		rel := strings.IndexByte(s[off:], '$')
		if rel < 0 {
			return -1
		}
		idx := off + rel
		if hasASCIIFoldPrefix(s[idx:], mathPrefix) {
			return idx
		}
		off = idx + 1
	}
	return -1
}

func containsMathExpr(s string) bool {
	return len(s) >= len(mathPrefix)+2 && indexMathPrefix(s) >= 0
}

// evalMathExpressions evaluates inline Streamer.bot-style $math(...)$ expressions.
// Any malformed or unresolvable expression (e.g. missing variable values) is left intact.
func evalMathExpressions(in string) string {
	if !containsMathExpr(in) {
		return in
	}

	var b strings.Builder
	b.Grow(len(in))

	i := 0
	for i < len(in) {
		rel := indexMathPrefix(in[i:])
		if rel < 0 {
			b.WriteString(in[i:])
			break
		}
		start := i + rel
		b.WriteString(in[i:start])

		exprStart := start + len(mathPrefix)
		endParen, ok := findClosingMathToken(in, exprStart)
		if !ok {
			b.WriteString(in[start : start+len(mathPrefix)])
			i = exprStart
			continue
		}

		expr := in[exprStart:endParen]
		val, err := evalMathExpr(expr)
		if err != nil {
			b.WriteString(in[start : endParen+2])
			i = endParen + 2
			continue
		}

		b.WriteString(formatMathResult(val))
		i = endParen + 2
	}

	return b.String()
}

func findClosingMathToken(s string, exprStart int) (int, bool) {
	depth := 1
	for j := exprStart; j < len(s); j++ {
		switch s[j] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				if j+1 < len(s) && s[j+1] == '$' {
					return j, true
				}
				return 0, false
			}
		}
	}
	return 0, false
}

func formatMathResult(v float64) string {
	if v == 0 {
		return "0"
	}
	return strconv.FormatFloat(v, 'f', -1, 64)
}

type mathParser struct {
	src   string
	pos   int
	depth int
}

func evalMathExpr(expr string) (float64, error) {
	p := &mathParser{src: expr}
	val, err := p.parseAddSub()
	if err != nil {
		return 0, err
	}
	p.skipSpace()
	if p.pos < len(p.src) {
		return 0, fmt.Errorf("unexpected trailing token %q", p.src[p.pos:])
	}
	if math.IsNaN(val) || math.IsInf(val, 0) {
		return 0, errors.New("non-finite math result")
	}
	return val, nil
}

func (p *mathParser) skipSpace() {
	for p.pos < len(p.src) {
		switch p.src[p.pos] {
		case ' ', '\t', '\n', '\r':
			p.pos++
		default:
			return
		}
	}
}

func (p *mathParser) enter() error {
	p.depth++
	if p.depth > maxMathDepth {
		return errors.New("expression nesting too deep")
	}
	return nil
}

func (p *mathParser) leave() {
	p.depth--
}

func (p *mathParser) parseAddSub() (float64, error) {
	if err := p.enter(); err != nil {
		return 0, err
	}
	defer p.leave()

	left, err := p.parseMulDiv()
	if err != nil {
		return 0, err
	}
	for {
		p.skipSpace()
		if p.pos >= len(p.src) {
			break
		}
		op := p.src[p.pos]
		if op != '+' && op != '-' {
			break
		}
		p.pos++
		right, err := p.parseMulDiv()
		if err != nil {
			return 0, err
		}
		if op == '+' {
			left += right
		} else {
			left -= right
		}
	}
	return left, nil
}

func (p *mathParser) parseMulDiv() (float64, error) {
	left, err := p.parsePower()
	if err != nil {
		return 0, err
	}
	for {
		p.skipSpace()
		if p.pos >= len(p.src) {
			break
		}
		op := p.src[p.pos]
		if op != '*' && op != '/' && op != '%' && op != '#' {
			break
		}
		p.pos++
		right, err := p.parsePower()
		if err != nil {
			return 0, err
		}
		switch op {
		case '*':
			left *= right
		case '/':
			if right == 0 {
				return 0, errors.New("division by zero")
			}
			left /= right
		case '%', '#':
			if right == 0 {
				return 0, errors.New("modulo by zero")
			}
			left = math.Mod(left, right)
		}
	}
	return left, nil
}

func (p *mathParser) parsePower() (float64, error) {
	base, err := p.parseUnary()
	if err != nil {
		return 0, err
	}
	p.skipSpace()
	if p.pos < len(p.src) && p.src[p.pos] == '^' {
		p.pos++
		exp, err := p.parsePower()
		if err != nil {
			return 0, err
		}
		return math.Pow(base, exp), nil
	}
	return base, nil
}

func (p *mathParser) parseUnary() (float64, error) {
	if err := p.enter(); err != nil {
		return 0, err
	}
	defer p.leave()

	p.skipSpace()
	if p.pos < len(p.src) {
		switch p.src[p.pos] {
		case '+':
			p.pos++
			return p.parseUnary()
		case '-':
			p.pos++
			v, err := p.parseUnary()
			return -v, err
		}
	}
	return p.parsePrimary()
}

func (p *mathParser) parsePrimary() (float64, error) {
	p.skipSpace()
	if p.pos >= len(p.src) {
		return 0, errors.New("unexpected end of math expression")
	}
	ch := p.src[p.pos]
	if ch == '(' {
		p.pos++
		val, err := p.parseAddSub()
		if err != nil {
			return 0, err
		}
		p.skipSpace()
		if p.pos >= len(p.src) || p.src[p.pos] != ')' {
			return 0, errors.New("missing closing parenthesis")
		}
		p.pos++
		return val, nil
	}
	if isMathIdentStart(ch) {
		return p.parseFuncCall()
	}
	return p.parseNumber()
}

func (p *mathParser) parseFuncCall() (float64, error) {
	start := p.pos
	for p.pos < len(p.src) && (isMathIdentStart(p.src[p.pos]) || (p.src[p.pos] >= '0' && p.src[p.pos] <= '9')) {
		p.pos++
	}
	name := strings.ToLower(p.src[start:p.pos])
	p.skipSpace()
	if p.pos >= len(p.src) || p.src[p.pos] != '(' {
		return 0, fmt.Errorf("unknown identifier %q", name)
	}
	p.pos++ // consume '('

	var args []float64
	p.skipSpace()
	if p.pos < len(p.src) && p.src[p.pos] != ')' {
		for {
			arg, err := p.parseAddSub()
			if err != nil {
				return 0, err
			}
			args = append(args, arg)
			p.skipSpace()
			if p.pos >= len(p.src) {
				return 0, errors.New("unterminated function arguments")
			}
			if p.src[p.pos] == ',' {
				p.pos++
				continue
			}
			if p.src[p.pos] == ')' {
				break
			}
			return 0, fmt.Errorf("unexpected character %q in function call", p.src[p.pos])
		}
	}
	if p.pos >= len(p.src) || p.src[p.pos] != ')' {
		return 0, errors.New("missing ')' in function call")
	}
	p.pos++ // consume ')'
	return evalMathFunction(name, args)
}

func evalMathFunction(name string, args []float64) (float64, error) {
	switch name {
	case "round":
		if len(args) < 1 || len(args) > 2 {
			return 0, errors.New("round expects 1 or 2 arguments")
		}
		decimals := 0
		if len(args) == 2 {
			decimals = int(math.Trunc(args[1]))
			if decimals < 0 {
				decimals = 0
			} else if decimals > maxRoundDecimal {
				decimals = maxRoundDecimal
			}
		}
		scale := math.Pow10(decimals)
		return math.Round(args[0]*scale) / scale, nil
	case "floor":
		if len(args) != 1 {
			return 0, errors.New("floor expects 1 argument")
		}
		return math.Floor(args[0]), nil
	case "ceil":
		if len(args) != 1 {
			return 0, errors.New("ceil expects 1 argument")
		}
		return math.Ceil(args[0]), nil
	case "abs":
		if len(args) != 1 {
			return 0, errors.New("abs expects 1 argument")
		}
		return math.Abs(args[0]), nil
	case "sqrt":
		if len(args) != 1 || args[0] < 0 {
			return 0, errors.New("sqrt expects 1 non-negative argument")
		}
		return math.Sqrt(args[0]), nil
	case "min":
		if len(args) == 0 {
			return 0, errors.New("min expects at least 1 argument")
		}
		best := args[0]
		for _, v := range args[1:] {
			if v < best {
				best = v
			}
		}
		return best, nil
	case "max":
		if len(args) == 0 {
			return 0, errors.New("max expects at least 1 argument")
		}
		best := args[0]
		for _, v := range args[1:] {
			if v > best {
				best = v
			}
		}
		return best, nil
	case "pow":
		if len(args) != 2 {
			return 0, errors.New("pow expects 2 arguments")
		}
		return math.Pow(args[0], args[1]), nil
	default:
		return 0, fmt.Errorf("unknown math function %q", name)
	}
}

func (p *mathParser) parseNumber() (float64, error) {
	start := p.pos
	hasDigit := false
	hasDot := false
	for p.pos < len(p.src) {
		ch := p.src[p.pos]
		switch {
		case ch >= '0' && ch <= '9':
			hasDigit = true
			p.pos++
		case ch == '.' && !hasDot:
			hasDot = true
			p.pos++
		default:
			goto done
		}
	}
done:
	if !hasDigit {
		return 0, fmt.Errorf("expected number at %q", p.src[start:])
	}
	val, err := strconv.ParseFloat(p.src[start:p.pos], 64)
	if err != nil {
		return 0, err
	}
	return val, nil
}

func isMathIdentStart(ch byte) bool {
	return (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '_'
}
