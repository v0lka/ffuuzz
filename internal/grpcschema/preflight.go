package grpcschema

import (
	"strings"
	"unicode/utf8"
)

// Restrict virtual paths before any resolver sees them, on every platform.
func validName(name string) bool {
	if len(name) == 0 || len(name) > 200 || !strings.HasSuffix(name, ".proto") {
		return false
	}
	for _, segment := range strings.Split(name, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
		for _, c := range []byte(segment) {
			if identifierByte(c) || c == '-' || c == '.' {
				continue
			}
			return false
		}
	}
	return true
}

func identifierByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_'
}

func matchingDelimiter(open, close byte) bool {
	return open == '{' && close == '}' || open == '[' && close == ']' || open == '(' && close == ')' || open == '<' && close == '>'
}

// Skip literals and comments while bounding recursion and token amplification.
// Full protobuf syntax and import validation remain the compiler's responsibility.
func preflight(source string) (int, error) {
	if !utf8.ValidString(source) || strings.IndexByte(source, 0) >= 0 {
		return 0, ErrInvalid
	}
	tokens := 0
	var stack []byte
	for i := 0; i < len(source); {
		c := source[i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			i++
			continue
		}
		if c == '/' && i+1 < len(source) {
			if source[i+1] == '/' {
				i += 2
				for i < len(source) && source[i] != '\n' {
					i++
				}
				continue
			}
			if source[i+1] == '*' {
				end := strings.Index(source[i+2:], "*/")
				if end < 0 {
					return 0, ErrInvalid
				}
				i += end + 4
				continue
			}
		}
		tokens++
		if tokens > MaxTokens {
			return 0, ErrLimit
		}
		if c == '\'' || c == '"' {
			quote := c
			i++
			closed := false
			for i < len(source) {
				if source[i] == '\\' {
					i += 2
					continue
				}
				if source[i] == quote {
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return 0, ErrInvalid
			}
			continue
		}
		switch c {
		case '{', '[', '(', '<':
			stack = append(stack, c)
			if len(stack) > MaxNesting {
				return 0, ErrLimit
			}
		case '}', ']', ')', '>':
			if len(stack) == 0 {
				return 0, ErrInvalid
			}
			open := stack[len(stack)-1]
			if !matchingDelimiter(open, c) {
				return 0, ErrInvalid
			}
			stack = stack[:len(stack)-1]
		}
		// Limit identifiers and number tokens; long strings are bounded by file size.
		if identifierByte(c) {
			start := i
			for i < len(source) {
				b := source[i]
				if !identifierByte(b) {
					break
				}
				i++
			}
			if i-start > 128 {
				return 0, ErrLimit
			}
			continue
		}
		i++
	}
	if len(stack) != 0 {
		return 0, ErrInvalid
	}
	return tokens, nil
}
