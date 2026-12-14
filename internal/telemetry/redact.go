package telemetry

import (
	"encoding/json"
)

// RedactRecords scrubs sensitive strings from decoded log bodies and attributes using redact.
func RedactRecords(records []Record, redact func(string) string) {
	if redact == nil || len(records) == 0 {
		return
	}
	for i := range records {
		if len(records[i].Body) > 0 {
			if scrubbed, changed := redactJSONValue(records[i].Body, redact); changed {
				records[i].Body = scrubbed
			}
		}
		for k, raw := range records[i].Attributes {
			if scrubbed, changed := redactJSONValue(raw, redact); changed {
				records[i].Attributes[k] = scrubbed
			}
		}
	}
}

func redactJSONValue(raw json.RawMessage, redact func(string) string) (json.RawMessage, bool) {
	if len(raw) == 0 {
		return raw, false
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return raw, false
	}
	updated, changed := redactAny(decoded, redact)
	if !changed {
		return raw, false
	}
	out, err := json.Marshal(updated)
	if err != nil {
		return raw, false
	}
	return out, true
}

func redactAny(v any, redact func(string) string) (any, bool) {
	switch x := v.(type) {
	case string:
		next := redact(x)
		return next, next != x
	case []any:
		changed := false
		for i, elem := range x {
			next, c := redactAny(elem, redact)
			if c {
				x[i] = next
				changed = true
			}
		}
		return x, changed
	case map[string]any:
		changed := false
		for k, elem := range x {
			next, c := redactAny(elem, redact)
			if c {
				x[k] = next
				changed = true
			}
		}
		return x, changed
	default:
		return v, false
	}
}
