package config

import (
	"errors"
	"fmt"
	"strings"
)

// This file is the VALUE GRAMMAR of the config file: one right-hand side at a
// time — a basic string, a decimal integer, or a one-line array of strings.
//
// It is separate from toml.go (the file walk, the tables and the errors) because
// the grammar is what a reader checks when a line is rejected, and it has no
// business knowing about line numbers.

// ParseValue reads one right-hand side.
func ParseValue(raw string) (Value, error) {
	if raw == "" {
		return Value{}, errors.New("empty value; write \"\" for an empty string")
	}
	switch {
	case strings.HasPrefix(raw, `"`):
		s, rest, err := ParseBasicString(raw)
		if err != nil {
			return Value{}, err
		}
		if strings.TrimSpace(rest) != "" {
			return Value{}, fmt.Errorf("trailing %q after a string value", strings.TrimSpace(rest))
		}
		return Value{Kind: KindString, Str: s}, nil
	case raw == "true" || raw == "false":
		// A boolean is PARSED rather than refused, so an unknown key holding one
		// is reported as "unknown key" and not as "unsupported value". The
		// difference is the operator's whole diagnosis: `watch = true` is a key
		// this daemon does not have, and the old error accused the value.
		return Value{Kind: KindBool, Bool: raw == "true"}, nil
	case strings.HasPrefix(raw, "["):
		if !strings.HasSuffix(raw, "]") {
			return Value{}, errors.New("array must be closed with ] on the same line")
		}
		inner := strings.TrimSpace(raw[1 : len(raw)-1])
		out := Value{Kind: KindArray}
		if inner == "" {
			return out, nil
		}
		rest := inner
		for {
			rest = strings.TrimSpace(rest)
			if !strings.HasPrefix(rest, `"`) {
				return Value{}, fmt.Errorf("array element %q is not a string; only strings are "+
					"supported in an array", rest)
			}
			s, after, err := ParseBasicString(rest)
			if err != nil {
				return Value{}, err
			}
			out.Array = append(out.Array, s)
			rest = strings.TrimSpace(after)
			if rest == "" {
				return out, nil
			}
			if rest[0] != ',' {
				return Value{}, fmt.Errorf("array elements must be separated by commas; found %q", rest)
			}
			rest = rest[1:]
		}
	case strings.HasPrefix(raw, "'"):
		return Value{}, errors.New("literal strings (') are not supported; use \"...\"")
	case strings.HasPrefix(raw, "{"):
		return Value{}, errors.New("inline tables are not supported")
	default:
		if n, err := ParseDecimal(raw); err == nil {
			return Value{Kind: KindInt, Int: n}, nil
		}
		return Value{}, fmt.Errorf("%q is not a value this file supports: quote it as a "+
			"string, or write a decimal integer", raw)
	}
}

// ParseBasicString reads a "..." string and returns it with the text after it.
func ParseBasicString(raw string) (string, string, error) {
	var b strings.Builder
	for i := 1; i < len(raw); i++ {
		switch c := raw[i]; c {
		case '\\':
			if i+1 >= len(raw) {
				return "", "", errors.New("a string ends in a lone backslash")
			}
			i++
			switch raw[i] {
			case '"':
				b.WriteByte('"')
			case '\\':
				b.WriteByte('\\')
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			default:
				return "", "", fmt.Errorf("unsupported escape \\%c", raw[i])
			}
		case '"':
			return b.String(), raw[i+1:], nil
		default:
			b.WriteByte(c)
		}
	}
	return "", "", errors.New("unterminated string")
}

// ParseDecimal reads a base-10 integer in the signed 32-bit range, with an
// optional sign.
func ParseDecimal(raw string) (int64, error) {
	if raw == "" {
		return 0, errors.New("not a decimal integer")
	}
	var n int64
	var sign int64 = 1
	i := 0
	if raw[0] == '-' || raw[0] == '+' {
		if raw[0] == '-' {
			sign = -1
		}
		i++
	}
	if i == len(raw) {
		return 0, errors.New("sign with no digits")
	}
	limit := int64(1<<31 - 1)
	if sign < 0 {
		limit = 1 << 31
	}
	for ; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return 0, errors.New("not a decimal integer")
		}
		n = n*10 + int64(raw[i]-'0')
		if n > limit {
			return 0, errors.New("integer out of range")
		}
	}
	return sign * n, nil
}
