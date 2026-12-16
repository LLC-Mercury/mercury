package tsstrip

// A small recogniser for the type grammar: it only finds where a type ends.
// It never builds a tree and does not check the type.

var typePunct = map[string]bool{
	",": true, ".": true, "|": true, "&": true, "[": true, "]": true, "(": true, ")": true, "{": true, "}": true,
	":": true, "?": true, "=>": true, "=": true, "-": true, "...": true, "<": true, ">": true, "*": true,
}

// skipAngle returns the index after the ">" that closes the "<" at i, or -1.
func (s *stripper) skipAngle(i int) int { return s.angleEnd(i, false) }

// skipAngleChecked is skipAngle for a "<" that may just be a comparison: the
// content must look like types.
func (s *stripper) skipAngleChecked(i int) int { return s.angleEnd(i, true) }

func (s *stripper) angleEnd(i int, strict bool) int {
	depth := 0
	for j := i; j < len(s.toks); j++ {
		t := &s.toks[j]
		switch {
		case t.is("<"):
			depth++
		case t.is(">"):
			depth--
			if depth == 0 {
				return j + 1
			}
		case t.is("(") || t.is("[") || t.is("{") || t.kind == kTmplHead:
			e := s.templateEnd(j)
			if e < 0 {
				return -1
			}
			j = e
		case t.kind == kEOF || t.is(";"):
			return -1
		case strict && t.kind == kPunct && !typePunct[t.text]:
			return -1
		case strict && t.kind == kRegex:
			return -1
		}
	}
	return -1
}

// skipType returns the index after the type that starts at i, or -1.
func (s *stripper) skipType(i int) int { return s.typeAt(i, 0) }

func (s *stripper) typeAt(i, d int) int {
	if d > 60 {
		return -1
	}
	if s.at(i).is("|") || s.at(i).is("&") {
		i++
	}
	i = s.operand(i, d)
	for i > 0 {
		t := s.at(i)
		switch {
		case t.is("|") || t.is("&"):
			i = s.operand(i+1, d)
		case t.id("extends") && !t.nlBefore:
			// a conditional type: A extends B ? C : D
			j := s.typeAt(i+1, d+1)
			if j < 0 || !s.at(j).is("?") {
				return i
			}
			if j = s.typeAt(j+1, d+1); j < 0 || !s.at(j).is(":") {
				return i
			}
			i = s.typeAt(j+1, d+1)
		default:
			return i
		}
	}
	return -1
}

func (s *stripper) startsOperand(i int) bool {
	t := s.at(i)
	switch t.kind {
	case kIdent, kStr, kNum, kTmplFull, kTmplHead:
		return true
	case kPunct:
		return t.text == "(" || t.text == "{" || t.text == "[" || t.text == "<" || t.text == "-"
	}
	return false
}

func (s *stripper) postfix(j int) int {
	for j > 0 && s.at(j).is("[") && !s.at(j).nlBefore {
		m := s.match[j]
		if m < 0 {
			return -1
		}
		j = m + 1
	}
	return j
}

func (s *stripper) operand(i, d int) int {
	if i < 0 || d > 60 {
		return -1
	}
	t := s.at(i)
	switch {
	case t.kind == kIdent:
		switch t.text {
		case "keyof", "unique", "readonly", "infer", "asserts", "typeof":
			if s.startsOperand(i+1) && !s.at(i+1).nlBefore {
				return s.operand(i+1, d+1)
			}
		case "new", "abstract":
			j := i + 1
			if t.text == "abstract" && s.at(j).id("new") {
				j++
			}
			if s.at(j).is("<") {
				if j = s.skipAngle(j); j < 0 {
					return -1
				}
			}
			if s.at(j).is("(") && s.match[j] > 0 && s.at(s.match[j]+1).is("=>") {
				return s.typeAt(s.match[j]+2, d+1)
			}
		}
		j := i + 1
		if t.text == "import" && s.at(j).is("(") && s.match[j] > 0 {
			j = s.match[j] + 1
		}
		for s.at(j).is(".") && s.at(j+1).kind == kIdent {
			j += 2
		}
		if s.at(j).is("<") && !s.at(j).nlBefore {
			if j = s.skipAngle(j); j < 0 {
				return -1
			}
		}
		if s.at(j).id("is") && !s.at(j).nlBefore && s.startsOperand(j+1) {
			return s.typeAt(j+1, d+1) // a type predicate: x is T
		}
		return s.postfix(j)
	case t.kind == kStr || t.kind == kNum || t.kind == kTmplFull:
		return s.postfix(i + 1)
	case t.kind == kTmplHead:
		e := s.templateEnd(i)
		if e < 0 {
			return -1
		}
		return s.postfix(e + 1)
	case t.is("-") && s.at(i+1).kind == kNum:
		return s.postfix(i + 2)
	case t.is("("):
		m := s.match[i]
		if m < 0 {
			return -1
		}
		if s.at(m+1).is("=>") && s.functionTypeParams(i) {
			return s.typeAt(m+2, d+1) // a function type
		}
		return s.postfix(m + 1)
	case t.is("<"):
		e := s.skipAngle(i)
		if e < 0 || !s.at(e).is("(") || s.match[e] < 0 || !s.at(s.match[e]+1).is("=>") {
			return -1
		}
		return s.typeAt(s.match[e]+2, d+1)
	case t.is("{") || t.is("["):
		m := s.match[i]
		if m < 0 {
			return -1
		}
		return s.postfix(m + 1)
	}
	return -1
}

// functionTypeParams tells a function type's parameter list from a
// parenthesised type when "=>" follows the ")": in `(): ((x: T) => R) => body`
// the "=>" after the outer parentheses belongs to the arrow function.
func (s *stripper) functionTypeParams(open int) bool {
	n1 := s.at(open + 1)
	switch {
	case n1.is(")") || n1.is("..."):
		return true
	case n1.kind == kIdent:
		n2 := s.at(open + 2)
		return n2.is(":") || n2.is(",") || n2.is("?") || n2.is("=") || n2.is(")")
	case n1.is("{") || n1.is("["):
		if m := s.match[open+1]; m > 0 {
			n := s.at(m + 1)
			return n.is(":") || n.is(",") || n.is("?") || n.is("=") || n.is(")")
		}
	}
	return false
}
