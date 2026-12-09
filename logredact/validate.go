package logredact

import (
	"bytes"
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"
)

var policy struct {
	Components, Severities, Metrics []string
	TimestampPattern                string
}

var timestampPattern *regexp.Regexp

func init() {
	if err := json.Unmarshal([]byte(policyJSON), &policy); err != nil {
		panic(err)
	}
	timestampPattern = regexp.MustCompile(policy.TimestampPattern)
}

// A map unmarshal silently overwrites duplicate keys. Reject them at every
// depth before accepting the original field order and bytes from the wire.
func readValue(d *json.Decoder) (any, error) {
	token, err := d.Token()
	if err != nil {
		return nil, errProtocol
	}
	switch token {
	case json.Delim('{'):
		object := make(map[string]any)
		for d.More() {
			key, err := d.Token()
			name, ok := key.(string)
			if err != nil || !ok {
				return nil, errProtocol
			}
			if _, duplicate := object[name]; duplicate {
				return nil, errProtocol
			}
			object[name], err = readValue(d)
			if err != nil {
				return nil, err
			}
		}
		if end, err := d.Token(); err != nil || end != json.Delim('}') {
			return nil, errProtocol
		}
		return object, nil
	case json.Delim('['):
		var array []any
		for d.More() {
			value, err := readValue(d)
			if err != nil {
				return nil, err
			}
			array = append(array, value)
		}
		if end, err := d.Token(); err != nil || end != json.Delim(']') {
			return nil, errProtocol
		}
		return array, nil
	default:
		return token, nil
	}
}

func maskedLeaves(value any) bool {
	switch value := value.(type) {
	case map[string]any:
		for _, child := range value {
			if !maskedLeaves(child) {
				return false
			}
		}
	case []any:
		for _, child := range value {
			if !maskedLeaves(child) {
				return false
			}
		}
	default:
		return value == "###"
	}
	return true
}

func uintValue(value any) bool {
	number, ok := value.(json.Number)
	if !ok {
		return false
	}
	n, err := strconv.ParseUint(number.String(), 10, 53)
	return err == nil && strconv.FormatUint(n, 10) == number.String()
}

func validatedRecord(line []byte) ([]byte, error) {
	// json.Valid also enforces a nesting limit before the recursive walk.
	if !json.Valid(line) || !utf8.Valid(line) {
		return nil, errProtocol
	}
	d := json.NewDecoder(bytes.NewReader(line))
	d.UseNumber()
	root, err := readValue(d)
	event, ok := root.(map[string]any)
	if err != nil || !ok {
		return nil, errProtocol
	}

	// Remove only the reviewed scalar values from this validation copy.
	// Every remaining leaf, including new MongoDB attributes, must be masked.
	component, _ := event["c"].(string)
	severity, _ := event["s"].(string)
	if (component != "###" && !slices.Contains(policy.Components, component)) ||
		(severity != "###" && !slices.Contains(policy.Severities, severity)) || !uintValue(event["id"]) {
		return nil, errProtocol
	}
	date, _ := event["t"].(map[string]any)
	stamp, ok := date["$date"].(string)
	if !ok || !timestampPattern.MatchString(stamp) {
		return nil, errProtocol
	}
	if _, err := time.Parse(time.RFC3339Nano, stamp); err != nil {
		return nil, err
	}
	delete(date, "$date")
	if component == "COMMAND" && event["id"] == json.Number("51803") && event["msg"] == "Slow query" {
		delete(event, "msg")
		attrs, _ := event["attr"].(map[string]any)
		for _, key := range policy.Metrics {
			if uintValue(attrs[key]) {
				delete(attrs, key)
			}
		}
	}
	delete(event, "id")
	delete(event, "c")
	delete(event, "s")
	if !maskedLeaves(event) {
		return nil, errProtocol
	}
	return line, nil
}
