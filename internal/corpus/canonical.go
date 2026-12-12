//go:build pengoracle

// Package corpus runs the language-neutral conformance corpus
// (corpus/README.md) against an engine that implements the CLI contract
// (docs/rust-compat-contract.md), normally pengoracle, the Go engine. It
// loads and schema-checks the corpus, runs vectors and scenarios,
// projects, matches and digests the results exactly as corpus/README.md
// says, so its digest lines can be compared with the Rust runner's.
package corpus

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"sort"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Decode reads one JSON value with numbers kept as json.Number, so
// integers beyond 2^53 survive and no float ever appears.
func Decode(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("trailing data after the JSON value")
	}
	return v, nil
}

// Canonical returns the canonical encoding of corpus/README.md
// ("Digests"): no whitespace, object keys sorted by their UTF-8 bytes,
// integers in plain decimal, strings with only printable ASCII left as
// is. v must hold only what Decode produces (nil, bool, json.Number,
// string, []any, map[string]any); a non-integer number is an error.
func Canonical(v any) ([]byte, error) {
	var b bytes.Buffer
	if err := writeCanonical(&b, v); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func writeCanonical(b *bytes.Buffer, v any) error {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if x {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case json.Number:
		s, err := canonicalInt(string(x))
		if err != nil {
			return err
		}
		b.WriteString(s)
	case int:
		b.WriteString(big.NewInt(int64(x)).String())
	case int64:
		b.WriteString(big.NewInt(x).String())
	case string:
		writeCanonicalString(b, x)
	case []any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := writeCanonical(b, e); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		// Go compares strings byte-wise, which is UTF-8 byte order.
		sort.Strings(keys)
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			writeCanonicalString(b, k)
			b.WriteByte(':')
			if err := writeCanonical(b, x[k]); err != nil {
				return err
			}
		}
		b.WriteByte('}')
	default:
		return fmt.Errorf("canonical: unsupported value of type %T", v)
	}
	return nil
}

// canonicalInt renders a JSON number that must be an integer: decimal,
// no exponent, no leading zeros, no sign on zero.
func canonicalInt(s string) (string, error) {
	if strings.ContainsAny(s, ".eE") {
		return "", fmt.Errorf("canonical: %s is not an integer (no floats occur in the corpus)", s)
	}
	n, ok := new(big.Int).SetString(s, 10)
	if !ok {
		return "", fmt.Errorf("canonical: bad number %q", s)
	}
	return n.String(), nil
}

const hexDigits = "0123456789abcdef"

func writeCanonicalString(b *bytes.Buffer, s string) {
	b.WriteByte('"')
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r >= 0x20 && r <= 0x7e:
			b.WriteByte(byte(r))
		case r > 0xffff:
			hi, lo := utf16.EncodeRune(r)
			writeU(b, hi)
			writeU(b, lo)
		default:
			// Invalid UTF-8 decodes as U+FFFD, as it does when JSON
			// is decoded; corpus strings are valid UTF-8 anyway.
			writeU(b, r)
		}
	}
	b.WriteByte('"')
}

func writeU(b *bytes.Buffer, r rune) {
	b.WriteString(`\u`)
	b.WriteByte(hexDigits[(r>>12)&0xf])
	b.WriteByte(hexDigits[(r>>8)&0xf])
	b.WriteByte(hexDigits[(r>>4)&0xf])
	b.WriteByte(hexDigits[r&0xf])
}

// Equal reports whether two decoded JSON values are equal: same
// canonical encoding.
func Equal(a, b any) bool {
	ca, errA := Canonical(a)
	cb, errB := Canonical(b)
	return errA == nil && errB == nil && bytes.Equal(ca, cb)
}
