//go:build pengoracle

package oracle

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/2kims/peng"
	"github.com/2kims/peng/internal/queries/sqlite"
	pengsqlite "github.com/2kims/peng/sqlite"
)

// ServeVectors runs `vectors --stdio` (contract section 7): one JSON
// request per line from r, one JSON response per line to w, flushed
// after each, until EOF. Blank lines are skipped. A request that cannot
// be parsed gets a usage error and the stream continues.
func ServeVectors(r io.Reader, w io.Writer) error {
	br := bufio.NewReader(r)
	for {
		line, err := br.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			if werr := writeLine(w, Respond(line)); werr != nil {
				return werr
			}
			if f, ok := w.(interface{ Flush() error }); ok {
				if ferr := f.Flush(); ferr != nil {
					return ferr
				}
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// Respond answers one vectors request (a JSON object). The response
// always has "ok" and echoes the request's "id" when it has one.
func Respond(line []byte) map[string]any {
	var req map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(line))
	if err := dec.Decode(&req); err != nil || dec.More() || req == nil {
		msg := "bad request: not a JSON object"
		if err != nil {
			msg = "bad request: " + err.Error()
		}
		return map[string]any{"ok": false, "error": usageError("%s", msg)}
	}
	resp, err := answer(req)
	if err != nil {
		resp = map[string]any{"ok": false, "error": usageError("%s", err.Error())}
	}
	if id, ok := req["id"]; ok {
		resp["id"] = id
	}
	return resp
}

func okResp(fields map[string]any) map[string]any {
	if fields == nil {
		fields = map[string]any{}
	}
	fields["ok"] = true
	return fields
}

func errResp(e Error) map[string]any {
	return map[string]any{"ok": false, "error": e}
}

func strField(req map[string]json.RawMessage, key string) (string, error) {
	raw, ok := req[key]
	if !ok {
		return "", fmt.Errorf("missing string field %q", key)
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", fmt.Errorf("field %q must be a string", key)
	}
	return s, nil
}

func b64Field(req map[string]json.RawMessage, key string) ([]byte, error) {
	s, err := strField(req, key)
	if err != nil {
		return nil, err
	}
	b, ok := decodeB64(s)
	if !ok {
		return nil, fmt.Errorf("field %q is not valid base64", key)
	}
	return b, nil
}

// decodeB64 is standard base64 with padding (RFC 4648 section 4). Go's
// decoder skips CR and LF; the contract's lines have none, so they are
// rejected here.
func decodeB64(s string) ([]byte, bool) {
	if strings.ContainsAny(s, "\r\n") {
		return nil, false
	}
	b, err := base64.StdEncoding.DecodeString(s)
	return b, err == nil
}

func answer(req map[string]json.RawMessage) (map[string]any, error) {
	kind, err := strField(req, "kind")
	if err != nil {
		return nil, err
	}
	switch kind {
	case "filename":
		in, err := strField(req, "input")
		if err != nil {
			return nil, err
		}
		v, n, d, ok := peng.OracleParseFilename(in)
		if !ok {
			return okResp(map[string]any{"match": false}), nil
		}
		return okResp(map[string]any{"match": true, "version": v, "name": n, "direction": d}), nil
	case "checksum":
		in, err := b64Field(req, "input_b64")
		if err != nil {
			return nil, err
		}
		return okResp(map[string]any{"checksum": pengsqlite.OracleChecksum(string(in))}), nil
	case "applied_at":
		in, err := strField(req, "input")
		if err != nil {
			return nil, err
		}
		t, perr := sqlite.ParseAppliedAt(in)
		if perr != nil {
			return errResp(Classify(perr)), nil
		}
		return okResp(map[string]any{"value": t.UTC().Format(time.RFC3339Nano)}), nil
	case "empty":
		in, err := b64Field(req, "input_b64")
		if err != nil {
			return nil, err
		}
		return okResp(map[string]any{"empty": pengsqlite.OracleIsEffectivelyEmpty(string(in))}), nil
	case "validator", "directive":
		label, err := strField(req, "label")
		if err != nil {
			return nil, err
		}
		in, err := b64Field(req, "input_b64")
		if err != nil {
			return nil, err
		}
		if kind == "validator" {
			if verr := pengsqlite.ValidateMigrationSQL(label, string(in)); verr != nil {
				return errResp(classifyLabeled(verr, label)), nil
			}
			return okResp(nil), nil
		}
		off, derr := pengsqlite.OracleForeignKeysDirective(label, string(in))
		if derr != nil {
			return errResp(classifyLabeled(derr, label)), nil
		}
		return okResp(map[string]any{"fk_off": off}), nil
	case "dsn":
		in, err := strField(req, "input")
		if err != nil {
			return nil, err
		}
		base := ""
		if raw, ok := req["base_dir"]; ok && string(raw) != "null" {
			if base, err = strField(req, "base_dir"); err != nil {
				return nil, err
			}
		}
		dsn, nerr := pengsqlite.NormalizeDSN(in, base)
		if nerr != nil {
			return errResp(Classify(nerr)), nil
		}
		return okResp(map[string]any{"dsn": dsn}), nil
	case "fk_encode":
		vals, err := fkValues(req)
		if err != nil {
			return nil, err
		}
		return okResp(map[string]any{"encoded": pengsqlite.OracleEncodeFKValues(vals)}), nil
	case "collect":
		dir, err := strField(req, "dir")
		if err != nil {
			return nil, err
		}
		ms, cerr := peng.CollectMigrations(dir)
		if cerr != nil {
			return errResp(Classify(cerr)), nil
		}
		list := make([]map[string]any, len(ms))
		for i, m := range ms {
			list[i] = map[string]any{
				"version":     m.Version,
				"name":        m.Name,
				"up_label":    m.UpPath,
				"down_label":  m.DownPath,
				"up_sha256":   pengsqlite.OracleChecksum(m.UpSQL),
				"down_sha256": pengsqlite.OracleChecksum(m.DownSQL),
			}
		}
		return okResp(map[string]any{"migrations": list}), nil
	default:
		return nil, fmt.Errorf("unknown kind %q", kind)
	}
}

// fkValues decodes an fk_encode request's values into what
// database/sql scans (nil, int64, float64, string, []byte).
func fkValues(req map[string]json.RawMessage) ([]any, error) {
	raw, ok := req["values"]
	if !ok {
		return nil, fmt.Errorf("missing array field \"values\"")
	}
	var items []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("field \"values\" must be an array of objects")
	}
	out := make([]any, len(items))
	for i, it := range items {
		if it == nil {
			return nil, fmt.Errorf("values[%d] must be an object", i)
		}
		ty, err := strField(it, "type")
		if err != nil {
			return nil, fmt.Errorf("values[%d]: %w", i, err)
		}
		switch ty {
		case "null":
			out[i] = nil
		case "integer":
			s, err := strField(it, "value")
			if err != nil {
				return nil, fmt.Errorf("values[%d]: %w", i, err)
			}
			n, err := strconv.ParseInt(s, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("values[%d]: bad integer %q", i, s)
			}
			out[i] = n
		case "real":
			s, err := strField(it, "value")
			if err != nil {
				return nil, fmt.Errorf("values[%d]: %w", i, err)
			}
			f, ok := parseReal(s)
			if !ok {
				return nil, fmt.Errorf("values[%d]: bad real %q", i, s)
			}
			out[i] = f
		case "text", "blob":
			b, err := b64Field(it, "value_b64")
			if err != nil {
				return nil, fmt.Errorf("values[%d]: %w", i, err)
			}
			if ty == "text" {
				out[i] = string(b)
			} else {
				out[i] = b
			}
		default:
			return nil, fmt.Errorf("values[%d]: unknown value type %q", i, ty)
		}
	}
	return out, nil
}

var reDecimal = regexp.MustCompile(`^[-+0-9.eE]+$`)

// parseReal accepts a decimal number or Inf, +Inf, -Inf, NaN
// (contract section 7).
func parseReal(s string) (float64, bool) {
	switch s {
	case "Inf", "+Inf", "-Inf", "NaN":
	default:
		if !reDecimal.MatchString(s) {
			return 0, false
		}
	}
	f, err := strconv.ParseFloat(s, 64)
	return f, err == nil
}
