package lualib

import (
	"fmt"
)

// The matcher implements Lua 5.1 patterns (lstrlib.c) without recursion.
// Every place where the C matcher recurses becomes a choice point on an
// explicit stack. A pattern position only moves forward, so the stack never
// holds more entries than the pattern has items, whatever the subject length.

const maxCaptures = 32

const (
	captureUnfinished = -1
	capturePosition   = -2
)

const patternEscape = '%'

// patternError is raised as a Lua error with the message of the C matcher.
type patternError struct{ message string }

func (e *patternError) Error() string { return e.message }

type capture struct {
	start  int
	length int
}

type choiceKind uint8

const (
	choiceOptional choiceKind = iota
	choiceMaxExpand
	choiceMinExpand
	undoStartCapture
	undoEndCapture
)

type choice struct {
	kind  choiceKind
	s     int
	p     int
	ep    int
	count int
	index int
	old   int
}

type matcher struct {
	source   string
	pattern  string
	level    int
	captures [maxCaptures]capture
	stack    []choice
	steps    int
	// tick runs every stepsPerTick steps so a long match honors the call
	// deadline and cancellation. It raises to stop the match.
	tick func()
}

const stepsPerTick = 4096

func newMatcher(source, pattern string, tick func()) *matcher {
	return &matcher{source: source, pattern: pattern, tick: tick}
}

func (m *matcher) fail(format string, arguments ...any) {
	panic(&patternError{message: fmt.Sprintf(format, arguments...)})
}

func (m *matcher) step() {
	m.steps++
	if m.steps%stepsPerTick == 0 && m.tick != nil {
		m.tick()
	}
}

func (m *matcher) reset() {
	m.level = 0
	m.stack = m.stack[:0]
}

func (m *matcher) checkCapture(l byte) int {
	index := int(l) - '1'
	if index < 0 || index >= m.level || m.captures[index].length == captureUnfinished {
		m.fail("invalid capture index")
	}
	return index
}

func (m *matcher) captureToClose() int {
	level := m.level - 1
	for ; level >= 0; level-- {
		if m.captures[level].length == captureUnfinished {
			return level
		}
	}
	m.fail("invalid pattern capture")
	return 0
}

// classEnd returns the index just after the single-character class at p.
func (m *matcher) classEnd(p int) int {
	pattern := m.pattern
	c := pattern[p]
	p++
	if c == patternEscape {
		if p >= len(pattern) {
			m.fail("malformed pattern (ends with '%%')")
		}
		return p + 1
	}
	if c == '[' {
		if p < len(pattern) && pattern[p] == '^' {
			p++
		}
		for {
			if p >= len(pattern) {
				m.fail("malformed pattern (missing ']')")
			}
			c := pattern[p]
			p++
			if c == patternEscape {
				if p >= len(pattern) {
					m.fail("malformed pattern (missing ']')")
				}
				p++
			}
			if p < len(pattern) && pattern[p] == ']' {
				return p + 1
			}
			if p >= len(pattern) {
				m.fail("malformed pattern (missing ']')")
			}
		}
	}
	return p
}

func isAlpha(c byte) bool   { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
func isDigit(c byte) bool   { return c >= '0' && c <= '9' }
func isLower(c byte) bool   { return c >= 'a' && c <= 'z' }
func isUpper(c byte) bool   { return c >= 'A' && c <= 'Z' }
func isSpace(c byte) bool   { return c == ' ' || c >= '\t' && c <= '\r' }
func isControl(c byte) bool { return c < 0x20 || c == 0x7f }
func isPunct(c byte) bool {
	return c >= 0x21 && c <= 0x2f || c >= 0x3a && c <= 0x40 || c >= 0x5b && c <= 0x60 || c >= 0x7b && c <= 0x7e
}
func isAlnum(c byte) bool { return isAlpha(c) || isDigit(c) }
func isHex(c byte) bool {
	return isDigit(c) || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

func toLower(c byte) byte {
	if isUpper(c) {
		return c + 32
	}
	return c
}

func matchClass(c byte, class byte) bool {
	var result bool
	switch toLower(class) {
	case 'a':
		result = isAlpha(c)
	case 'c':
		result = isControl(c)
	case 'd':
		result = isDigit(c)
	case 'l':
		result = isLower(c)
	case 'p':
		result = isPunct(c)
	case 's':
		result = isSpace(c)
	case 'u':
		result = isUpper(c)
	case 'w':
		result = isAlnum(c)
	case 'x':
		result = isHex(c)
	case 'z':
		result = c == 0
	default:
		return class == c
	}
	if isUpper(class) {
		return !result
	}
	return result
}

// matchBracketClass tests c against the set from p ('[') to ec (its ']').
func (m *matcher) matchBracketClass(c byte, p, ec int) bool {
	pattern := m.pattern
	signal := true
	if pattern[p+1] == '^' {
		signal = false
		p++
	}
	for p++; p < ec; p++ {
		if pattern[p] == patternEscape {
			p++
			if matchClass(c, pattern[p]) {
				return signal
			}
		} else if p+2 < ec && pattern[p+1] == '-' {
			if pattern[p] <= c && c <= pattern[p+2] {
				return signal
			}
			p += 2
		} else if pattern[p] == c {
			return signal
		}
	}
	return !signal
}

func (m *matcher) singleMatch(s, p, ep int) bool {
	if s >= len(m.source) {
		return false
	}
	c := m.source[s]
	switch m.pattern[p] {
	case '.':
		return true
	case patternEscape:
		return matchClass(c, m.pattern[p+1])
	case '[':
		return m.matchBracketClass(c, p, ep-1)
	default:
		return m.pattern[p] == c
	}
}

func (m *matcher) matchBalance(s, p int) int {
	if p+1 >= len(m.pattern) {
		m.fail("unbalanced pattern")
	}
	if s >= len(m.source) || m.source[s] != m.pattern[p] {
		return -1
	}
	open, close := m.pattern[p], m.pattern[p+1]
	depth := 1
	for s++; s < len(m.source); s++ {
		m.step()
		c := m.source[s]
		if c == close {
			depth--
			if depth == 0 {
				return s + 1
			}
		} else if c == open {
			depth++
		}
	}
	return -1
}

func (m *matcher) matchCapture(s int, l byte) int {
	index := m.checkCapture(l)
	captured := m.source[m.captures[index].start : m.captures[index].start+m.captures[index].length]
	if len(m.source)-s >= len(captured) && m.source[s:s+len(captured)] == captured {
		return s + len(captured)
	}
	return -1
}

func (m *matcher) push(entry choice) {
	m.stack = append(m.stack, entry)
}

// match returns the end of a match of the pattern from p against the
// subject from s, or -1.
func (m *matcher) match(s, p int) int {
	pattern := m.pattern
	for {
		m.step()
		if p >= len(pattern) {
			return s
		}
		matched := true
		switch pattern[p] {
		case '(':
			if m.level >= maxCaptures {
				m.fail("too many captures")
			}
			if p+1 < len(pattern) && pattern[p+1] == ')' {
				m.captures[m.level] = capture{start: s, length: capturePosition}
				p += 2
			} else {
				m.captures[m.level] = capture{start: s, length: captureUnfinished}
				p++
			}
			m.level++
			m.push(choice{kind: undoStartCapture})
			continue
		case ')':
			index := m.captureToClose()
			m.push(choice{kind: undoEndCapture, index: index, old: m.captures[index].length})
			m.captures[index].length = s - m.captures[index].start
			p++
			continue
		case '$':
			if p+1 == len(pattern) {
				if s == len(m.source) {
					return s
				}
				matched = false
				break
			}
		case patternEscape:
			if p+1 >= len(pattern) {
				m.fail("malformed pattern (ends with '%%')")
			}
			switch next := pattern[p+1]; {
			case next == 'b':
				s = m.matchBalance(s, p+2)
				if s < 0 {
					matched = false
					break
				}
				p += 4
				continue
			case next == 'f':
				p += 2
				if p >= len(pattern) || pattern[p] != '[' {
					m.fail("missing '[' after '%%f' in pattern")
				}
				ep := m.classEnd(p)
				var previous byte
				if s > 0 {
					previous = m.source[s-1]
				}
				var current byte
				if s < len(m.source) {
					current = m.source[s]
				}
				if !m.matchBracketClass(previous, p, ep-1) && m.matchBracketClass(current, p, ep-1) {
					p = ep
					continue
				}
				matched = false
			case isDigit(next):
				s = m.matchCapture(s, next)
				if s < 0 {
					matched = false
					break
				}
				p += 2
				continue
			}
		}
		if matched {
			ep := m.classEnd(p)
			single := m.singleMatch(s, p, ep)
			quantifier := byte(0)
			if ep < len(pattern) {
				quantifier = pattern[ep]
			}
			switch quantifier {
			case '?':
				if single {
					m.push(choice{kind: choiceOptional, s: s, ep: ep})
					s++
				}
				p = ep + 1
				continue
			case '*', '+':
				start := s
				if quantifier == '+' {
					if !single {
						matched = false
						break
					}
					start = s + 1
				}
				count := 0
				for m.singleMatch(start+count, p, ep) {
					m.step()
					count++
				}
				m.push(choice{kind: choiceMaxExpand, s: start, p: p, ep: ep, count: count})
				s = start + count
				p = ep + 1
				continue
			case '-':
				m.push(choice{kind: choiceMinExpand, s: s, p: p, ep: ep})
				p = ep + 1
				continue
			default:
				if !single {
					matched = false
					break
				}
				s++
				p = ep
				continue
			}
		}
		// The current path failed: resume the most recent choice point.
		resumed := false
		for !resumed && len(m.stack) > 0 {
			top := len(m.stack) - 1
			entry := m.stack[top]
			m.stack = m.stack[:top]
			switch entry.kind {
			case undoStartCapture:
				m.level--
			case undoEndCapture:
				m.captures[entry.index].length = entry.old
			case choiceOptional:
				s = entry.s
				p = entry.ep + 1
				resumed = true
			case choiceMaxExpand:
				if entry.count == 0 {
					continue
				}
				entry.count--
				m.push(entry)
				s = entry.s + entry.count
				p = entry.ep + 1
				resumed = true
			case choiceMinExpand:
				if !m.singleMatch(entry.s, entry.p, entry.ep) {
					continue
				}
				entry.s++
				m.push(entry)
				s = entry.s
				p = entry.ep + 1
				resumed = true
			}
		}
		if !resumed {
			return -1
		}
	}
}

// captureValue is one capture: a substring, or a 1-based position.
type captureValue struct {
	text       string
	position   int
	isPosition bool
}

// capture returns capture i of a match from s to e. Without explicit
// captures, capture 0 is the whole match.
func (m *matcher) capture(i, s, e int) captureValue {
	if i >= m.level {
		if i == 0 {
			return captureValue{text: m.source[s:e]}
		}
		m.fail("invalid capture index")
	}
	entry := m.captures[i]
	if entry.length == captureUnfinished {
		m.fail("unfinished capture")
	}
	if entry.length == capturePosition {
		return captureValue{position: entry.start + 1, isPosition: true}
	}
	return captureValue{text: m.source[entry.start : entry.start+entry.length]}
}

// captureCount is the number of values a match produces.
func (m *matcher) captureCount(wholeIfNone bool) int {
	if m.level == 0 && wholeIfNone {
		return 1
	}
	return m.level
}

const patternSpecials = "^$*+?.([%-"

func hasSpecials(pattern string) bool {
	for i := 0; i < len(pattern); i++ {
		for j := 0; j < len(patternSpecials); j++ {
			if pattern[i] == patternSpecials[j] {
				return true
			}
		}
	}
	return false
}
