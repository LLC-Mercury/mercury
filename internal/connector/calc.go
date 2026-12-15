package connector

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"
)

// evaluate computes an arithmetic expression. Grammar:
//
//	expr   = term { ("+" | "-") term }
//	term   = unary { ("*" | "/" | "%") unary }
//	unary  = ("-" | "+") unary | power
//	power  = atom [ "^" unary ]          (right-associative)
//	atom   = number | name | name "(" args ")" | "(" expr ")"
func evaluate(s string) (float64, error) {
	if len(s) > 1000 {
		return 0, errors.New("the expression is too long")
	}
	p := &calc{src: []rune(strings.ReplaceAll(s, "**", "^"))}
	v, err := p.expr(0)
	if err != nil {
		return 0, err
	}
	p.space()
	if p.pos < len(p.src) {
		return 0, fmt.Errorf("unexpected %q at position %d", string(p.src[p.pos]), p.pos+1)
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, errors.New("the result is not a finite number")
	}
	return v, nil
}

type calc struct {
	src []rune
	pos int
}

const maxDepth = 64

func (p *calc) space() {
	for p.pos < len(p.src) && unicode.IsSpace(p.src[p.pos]) {
		p.pos++
	}
}

func (p *calc) peek() rune {
	p.space()
	if p.pos < len(p.src) {
		return p.src[p.pos]
	}
	return 0
}

func (p *calc) expr(d int) (float64, error) {
	if d > maxDepth {
		return 0, errors.New("the expression is nested too deeply")
	}
	v, err := p.term(d)
	for err == nil {
		switch p.peek() {
		case '+', '-':
			op := p.src[p.pos]
			p.pos++
			var r float64
			if r, err = p.term(d); err == nil {
				if op == '+' {
					v += r
				} else {
					v -= r
				}
			}
		default:
			return v, nil
		}
	}
	return 0, err
}

func (p *calc) term(d int) (float64, error) {
	v, err := p.unary(d)
	for err == nil {
		switch p.peek() {
		case '*', '×', '/', ':', '%':
			op := p.src[p.pos]
			p.pos++
			var r float64
			if r, err = p.unary(d); err != nil {
				break
			}
			switch op {
			case '*', '×':
				v *= r
			case '/', ':':
				if r == 0 {
					return 0, errors.New("division by zero")
				}
				v /= r
			case '%':
				if r == 0 {
					return 0, errors.New("division by zero")
				}
				v = math.Mod(v, r)
			}
		default:
			return v, nil
		}
	}
	return 0, err
}

func (p *calc) unary(d int) (float64, error) {
	switch p.peek() {
	case '-', '−':
		p.pos++
		v, err := p.unary(d + 1)
		return -v, err
	case '+':
		p.pos++
		return p.unary(d + 1)
	}
	return p.power(d)
}

func (p *calc) power(d int) (float64, error) {
	v, err := p.atom(d)
	if err != nil {
		return 0, err
	}
	if p.peek() == '^' {
		p.pos++
		e, err := p.unary(d + 1)
		if err != nil {
			return 0, err
		}
		return math.Pow(v, e), nil
	}
	return v, nil
}

func (p *calc) atom(d int) (float64, error) {
	c := p.peek()
	switch {
	case c == '(':
		p.pos++
		v, err := p.expr(d + 1)
		if err != nil {
			return 0, err
		}
		if p.peek() != ')' {
			return 0, errors.New("a closing parenthesis is missing")
		}
		p.pos++
		return v, nil
	case unicode.IsDigit(c) || c == '.':
		start := p.pos
		for p.pos < len(p.src) && (unicode.IsDigit(p.src[p.pos]) || p.src[p.pos] == '.' || p.src[p.pos] == '_') {
			p.pos++
		}
		// exponent: 1e6, 2.5E-3
		if p.pos < len(p.src) && (p.src[p.pos] == 'e' || p.src[p.pos] == 'E') {
			q := p.pos + 1
			if q < len(p.src) && (p.src[q] == '+' || p.src[q] == '-') {
				q++
			}
			if q < len(p.src) && unicode.IsDigit(p.src[q]) {
				for q < len(p.src) && unicode.IsDigit(p.src[q]) {
					q++
				}
				p.pos = q
			}
		}
		v, err := strconv.ParseFloat(strings.ReplaceAll(string(p.src[start:p.pos]), "_", ""), 64)
		if err != nil {
			return 0, fmt.Errorf("bad number %q", string(p.src[start:p.pos]))
		}
		return v, nil
	case unicode.IsLetter(c):
		start := p.pos
		for p.pos < len(p.src) && (unicode.IsLetter(p.src[p.pos]) || unicode.IsDigit(p.src[p.pos])) {
			p.pos++
		}
		name := strings.ToLower(string(p.src[start:p.pos]))
		if p.peek() != '(' {
			switch name {
			case "pi", "π":
				return math.Pi, nil
			case "e":
				return math.E, nil
			}
			return 0, fmt.Errorf("unknown name %q", name)
		}
		p.pos++
		var args []float64
		if p.peek() != ')' {
			for {
				v, err := p.expr(d + 1)
				if err != nil {
					return 0, err
				}
				args = append(args, v)
				if p.peek() == ',' || p.peek() == ';' {
					p.pos++
					continue
				}
				break
			}
		}
		if p.peek() != ')' {
			return 0, errors.New("a closing parenthesis is missing")
		}
		p.pos++
		return call(name, args)
	case c == 0:
		return 0, errors.New("the expression ends too early")
	}
	return 0, fmt.Errorf("unexpected %q at position %d", string(c), p.pos+1)
}

func call(name string, a []float64) (float64, error) {
	one := func(f func(float64) float64) (float64, error) {
		if len(a) != 1 {
			return 0, fmt.Errorf("%s takes one argument", name)
		}
		return f(a[0]), nil
	}
	switch name {
	case "sqrt":
		if len(a) == 1 && a[0] < 0 {
			return 0, errors.New("square root of a negative number")
		}
		return one(math.Sqrt)
	case "abs":
		return one(math.Abs)
	case "floor":
		return one(math.Floor)
	case "ceil":
		return one(math.Ceil)
	case "ln":
		return one(math.Log)
	case "log10", "lg":
		return one(math.Log10)
	case "sin":
		return one(math.Sin)
	case "cos":
		return one(math.Cos)
	case "tan":
		return one(math.Tan)
	case "exp":
		return one(math.Exp)
	case "round":
		switch len(a) {
		case 1:
			return math.Round(a[0]), nil
		case 2:
			m := math.Pow(10, math.Round(a[1]))
			return math.Round(a[0]*m) / m, nil
		}
		return 0, errors.New("round takes a number and, optionally, digits")
	case "pow":
		if len(a) != 2 {
			return 0, errors.New("pow takes two arguments")
		}
		return math.Pow(a[0], a[1]), nil
	case "min", "max":
		if len(a) == 0 {
			return 0, fmt.Errorf("%s needs arguments", name)
		}
		v := a[0]
		for _, x := range a[1:] {
			if (name == "min") == (x < v) {
				v = x
			}
		}
		return v, nil
	}
	return 0, fmt.Errorf("unknown function %q", name)
}

// formatNumber prints a result without float noise: 0.1+0.2 gives 0.3.
func formatNumber(v float64) string {
	if v == math.Trunc(v) && math.Abs(v) < 1e15 {
		return strconv.FormatFloat(v, 'f', 0, 64)
	}
	s := strconv.FormatFloat(v, 'g', 12, 64)
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return strconv.FormatFloat(f, 'g', -1, 64)
	}
	return s
}
