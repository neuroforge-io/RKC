package brief

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"strconv"
	"strings"
	"unicode/utf8"
)

const maxMetricDepth = 128

// Metric returns the original spelling of the JSON number at an RFC 6901
// pointer. Validate even unrelated branches so ambiguous receipts fail closed.
func Metric(raw []byte, pointer string) (string, error) {
	return readMetric(raw, pointer, false)
}

// Count returns the number of immediate array elements or object members.
// Scalar values are rejected even when their spelling looks like a count.
func Count(raw []byte, pointer string) (string, error) {
	return readMetric(raw, pointer, true)
}

func readMetric(raw []byte, pointer string, count bool) (string, error) {
	if !utf8.Valid(raw) || !utf8.ValidString(pointer) {
		return "", errors.New("metric input must be UTF-8")
	}
	path, err := metricPath(pointer)
	if err != nil {
		return "", err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var result string
	var visit func(depth int, matched bool) error
	visit = func(depth int, matched bool) error {
		token, err := d.Token()
		if err != nil {
			return err
		}
		open, composite := token.(json.Delim)
		if !composite {
			if number, ok := token.(json.Number); ok && !count && matched && depth == len(path) {
				result = number.String()
			}
			return nil
		}
		if depth >= maxMetricDepth {
			return errors.New("metric JSON exceeds nesting limit")
		}
		descend := matched && depth < len(path)
		seen := make(map[string]struct{})
		i := 0
		for ; d.More(); i++ {
			var child bool
			if open == '{' {
				name, err := d.Token()
				if err != nil {
					return err
				}
				key, ok := name.(string)
				if !ok {
					return errors.New("invalid metric JSON member")
				}
				if _, exists := seen[key]; exists {
					return errors.New("duplicate JSON object key in metric receipt")
				}
				seen[key] = struct{}{}
				child = descend && key == path[depth]
			} else {
				// Exact spelling rejects leading zeroes, signs and the append token.
				child = descend && strconv.Itoa(i) == path[depth]
			}
			if err := visit(depth+1, child); err != nil {
				return err
			}
		}
		if count && matched && depth == len(path) {
			result = strconv.Itoa(i)
		}
		_, err = d.Token() // The decoder enforces matching delimiters.
		return err
	}
	if err := visit(0, true); err != nil {
		return "", err
	}
	if _, err := d.Token(); err != io.EOF {
		return "", errors.New("trailing data in metric receipt")
	}
	if result == "" && count {
		return "", errors.New("count pointer does not select an array or object")
	}
	if result == "" {
		return "", errors.New("metric pointer does not select a JSON number")
	}
	return result, nil
}

func metricPath(pointer string) ([]string, error) {
	if pointer == "" {
		return nil, nil
	}
	if pointer[0] != '/' || strings.Count(pointer, "/") > maxMetricDepth {
		return nil, errors.New("invalid or too deeply nested JSON pointer")
	}
	parts := strings.Split(pointer[1:], "/")
	for i, part := range parts {
		for j := 0; j < len(part); j++ {
			if part[j] == '~' && (j+1 == len(part) || (part[j+1] != '0' && part[j+1] != '1')) {
				return nil, errors.New("invalid JSON pointer escape")
			}
		}
		// Decode ~1 first, preserving the literal sequence ~1 encoded as ~01.
		parts[i] = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
	}
	return parts, nil
}

// Percent formats a part/total count ratio to 0–6 decimal places, rounding
// halves up. Both counts must be canonical nonnegative decimal integers.
func Percent(part, total string, decimals int) (string, error) {
	if decimals < 0 || decimals > 6 {
		return "", errors.New("percentage precision must be between 0 and 6")
	}
	count := func(s string) (*big.Int, bool) {
		// Keep oversized numeric literals out of arbitrary-precision arithmetic.
		if len(s) > 1024 {
			return nil, false
		}
		n, ok := new(big.Int).SetString(s, 10)
		return n, ok && n.Sign() >= 0 && n.String() == s
	}
	p, validPart := count(part)
	t, validTotal := count(total)
	if !validPart || !validTotal || t.Sign() == 0 || p.Cmp(t) > 0 {
		return "", errors.New("percentage requires integer counts with 0 <= part <= total and total > 0")
	}
	p.Mul(p, big.NewInt(100))
	return new(big.Rat).SetFrac(p, t).FloatString(decimals) + "%", nil
}
