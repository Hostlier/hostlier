package cli

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// humanPriority lists fields shown first because they identify a result.
var humanPriority = []string{"name", "app", "id", "kind", "type", "status", "state", "scope", "preset", "owner", "swarm", "swarmId", "host", "destination", "url", "route", "image", "server", "targetServer", "device", "revoked", "message"}

// humanAcronyms keeps familiar abbreviations capitalized in labels.
var humanAcronyms = map[string]string{"id": "ID", "url": "URL", "urls": "URLs", "ip": "IP", "api": "API", "cpu": "CPU", "tls": "TLS", "https": "HTTPS", "http": "HTTP", "dns": "DNS", "ssh": "SSH", "sha": "SHA", "pvc": "PVC", "ui": "UI", "s3": "S3", "db": "DB", "cli": "CLI", "oci": "OCI"}

// maxTableColumns keeps tables readable on an ordinary terminal.
const maxTableColumns = 6

// maxCellWidth truncates long table cells; full values remain available with --json.
const maxCellWidth = 48

// minTableCellWidth keeps shrunken wide-table cells readable instead of collapsing to slivers.
const minTableCellWidth = 18

// maxTableWidth caps rendered table width so rows do not wrap across ordinary terminals.
const maxTableWidth = 120

// maxInlineListItems and maxInlineListWidth decide when scalar slices expand into bullet lists.
const (
	maxInlineListItems = 4
	maxInlineListWidth = 72
)

// humanWriter renders the JSON data model as aligned text.
type humanWriter struct {
	b *strings.Builder
	// complete keeps empty values so approval reviews show every field.
	complete bool
}

// renderHuman formats a result for people; complete mode never hides empty fields.
func renderHuman(value any, complete bool) (string, error) {
	v, err := genericValue(value)
	// Encoding failures are reported rather than printing partial output.
	if err != nil {
		return "", err
	}
	var b strings.Builder
	h := humanWriter{b: &b, complete: complete}
	h.root(v)
	// When every field is empty, show the fields as "None" rather than nothing.
	if b.Len() == 0 && !complete && !emptyValue(v) {
		return renderHuman(value, true)
	}
	// A result with nothing to show still confirms the command finished.
	if b.Len() == 0 {
		return "Done.\n", nil
	}
	return b.String(), nil
}

// root chooses a layout for the top-level value.
func (h humanWriter) root(v any) {
	// Objects, lists and primitives each get their own layout.
	switch t := v.(type) {
	case map[string]any: // Objects become labelled fields or record collections.
		h.object(t, 0, "", false)
	case []any: // Lists become tables or separated blocks.
		h.list(t, 0)
	default: // A primitive prints on its own line.
		h.text(0, humanScalar(v))
	}
}

// text writes one indented line.
func (h humanWriter) text(depth int, line string) {
	h.b.WriteString(strings.Repeat("  ", depth) + line + "\n")
}

// blankLine inserts visual breathing room between sections or sibling record cards.
func (h humanWriter) blankLine() {
	h.b.WriteByte('\n')
}

// object prints scalar fields aligned first, then nested sections with clear separation.
func (h humanWriter) object(m map[string]any, depth int, skipKey string, rawLabels bool) {
	keys := objectKeys(m, rawLabels)
	scalars, nested := h.splitObjectKeys(m, keys, skipKey)
	h.scalars(m, scalars, depth, rawLabels)
	h.nestedSections(m, nested, depth, len(scalars) > 0, rawLabels)
}

// objectKeys chooses exact alphabetical order for identifier maps and priority order for schema objects.
func objectKeys(m map[string]any, rawLabels bool) []string {
	// Identifier maps keep exact sorted names so copy-pasteable keys are never reordered or mangled.
	if rawLabels {
		return sortedMapKeys(m)
	}
	return humanKeys(m)
}

// splitObjectKeys partitions visible fields into one-line scalars and multi-line sections.
func (h humanWriter) splitObjectKeys(m map[string]any, keys []string, skipKey string) ([]string, []string) {
	scalars, nested := []string{}, []string{}
	// Inspect each key in deterministic display order.
	for _, key := range keys {
		// Omit a single redundant identity field already shown in the enclosing card header.
		if key == skipKey {
			continue
		}
		// Hidden empties are dropped unless the review must be complete.
		if !h.visible(m[key]) {
			continue
		}
		// Primitive and compact primitive-list fields fit on one line.
		if inlineValue(m[key]) {
			scalars = append(scalars, key)
		} else {
			nested = append(nested, key)
		}
	}
	return scalars, nested
}

// nestedSections writes nested objects and collections with blank lines separating major collections.
func (h humanWriter) nestedSections(m map[string]any, nested []string, depth int, hadContent, rawLabels bool) {
	prevCollection := false
	// Render each nested section with breathing room around lists and record maps.
	for _, key := range nested {
		count, isCollection := isCollectionSection(key, m[key], h.complete)
		// Separate collections from preceding scalars and adjacent sections.
		if hadContent && (isCollection || prevCollection) {
			h.blankLine()
		}
		h.section(key, m[key], depth, activeCollectionKey(m, key), count, isCollection, rawLabels)
		hadContent = true
		prevCollection = isCollection
	}
}

// scalars prints aligned "Label:  value" lines.
func (h humanWriter) scalars(m map[string]any, keys []string, depth int, rawLabels bool) {
	width := 0
	// Align values on the longest label.
	for _, key := range keys {
		width = max(width, utf8.RuneCountInString(formatFieldLabel(key, rawLabels)))
	}
	// One line per field.
	for _, key := range keys {
		label := formatFieldLabel(key, rawLabels)
		value := fieldText(key, m[key], h.complete)
		h.text(depth, label+":"+strings.Repeat(" ", width-utf8.RuneCountInString(label)+2)+value)
	}
}

// formatFieldLabel keeps raw identifiers intact inside identifier maps and humanizes schema keys elsewhere.
func formatFieldLabel(key string, raw bool) string {
	// Identifier maps preserve exact names such as preset slugs or app names.
	if raw {
		return terminalSafe(key)
	}
	return humanLabel(key)
}

// section prints a labelled nested object, named record map, or list.
func (h humanWriter) section(key string, v any, depth int, activeKey string, count int, isCollection, rawLabel bool) {
	label := formatFieldLabel(key, rawLabel)
	header := label + ":"
	// Collection headings display their entry count instead of looking like an ordinary sub-field.
	if isCollection {
		header = fmt.Sprintf("%s (%d)", label, count)
	}
	h.text(depth, header)
	// Nested objects, record maps and lists use their own layouts.
	switch t := v.(type) {
	case map[string]any: // Named record maps become tables or separated cards; plain objects indent fields.
		h.sectionMap(key, t, depth+1, activeKey)
	case []any: // Lists indent their table or separated entries.
		h.list(t, depth+1)
	}
}

// sectionMap chooses between a record collection, an identifier map, and a plain nested object.
func (h humanWriter) sectionMap(key string, m map[string]any, depth int, activeKey string) {
	// Maps of named entities use exact keys and visual separation instead of colliding indented labels.
	if isRecordMap(key, m, h.complete) {
		h.recordMap(m, depth, activeKey)
		return
	}
	h.object(m, depth, "", isIdentifierMap(key, m))
}

// list prints a table for uniform objects, otherwise separated entries.
func (h humanWriter) list(items []any, depth int) {
	// Empty lists say so instead of printing nothing.
	if len(items) == 0 {
		h.text(depth, "None")
		return
	}
	// Uniform records read best as a table outside complete approval reviews.
	if !h.complete {
		// Only render a table when shared primitive columns can represent every item cleanly.
		if columns := tableColumns(items); len(columns) > 0 {
			h.table(items, columns, depth)
			return
		}
	}
	h.bulletList(items, depth)
}

// bulletList renders non-tabular lists with blank lines separating multi-line object items.
func (h humanWriter) bulletList(items []any, depth int) {
	prevMultiline := false
	// Print each item, adding vertical space around multi-line object blocks.
	for i, item := range items {
		multiline := isMultilineEntry(item)
		// Separate object blocks from adjacent list entries so boundaries stay unmistakable.
		if i > 0 && (multiline || prevMultiline) {
			h.blankLine()
		}
		h.entry(item, depth)
		prevMultiline = multiline
	}
}

// isMultilineEntry reports whether a list item renders across multiple lines.
func isMultilineEntry(item any) bool {
	_, isMap := item.(map[string]any)
	_, isList := item.([]any)
	return isMap || isList
}

// entry prints one bullet item; object entries indent their fields beneath it.
func (h humanWriter) entry(item any, depth int) {
	// Objects become indented field blocks, other values inline bullets.
	switch t := item.(type) {
	case map[string]any: // Objects show their identifying field after the bullet.
		title, titleKey := entryTitle(t)
		h.text(depth, "- "+title)
		skipKey := redundantHeaderKey(t, titleKey, title, h.complete)
		h.object(t, depth+1, skipKey, false)
	case []any: // Nested lists indent under a bare bullet.
		h.text(depth, "-")
		h.list(t, depth+1)
	default: // Primitives follow the bullet.
		h.text(depth, "- "+humanScalar(item))
	}
}

// table prints aligned columns with upper-case headers and an underline divider.
func (h humanWriter) table(items []any, columns []string, depth int) {
	rows := make([][]string, 0, len(items)+1)
	header := make([]string, len(columns))
	// Headers use the same labels as field lists.
	for i, column := range columns {
		header[i] = strings.ToUpper(humanLabel(column))
	}
	rows = append(rows, header)
	// Each object contributes one row.
	for _, item := range items {
		rows = append(rows, tableRow(item.(map[string]any), columns, h.complete))
	}
	widths := fitColumnWidths(rows, depth)
	// Header row sits above an explicit underline rule so rows scan immediately.
	h.text(depth, strings.TrimRight(padRow(rows[0], widths), " "))
	h.text(depth, strings.TrimRight(padRow(dividerRow(widths), widths), " "))
	// Pad every data cell to its fitted column width.
	for _, row := range rows[1:] {
		h.text(depth, strings.TrimRight(padRow(truncateRow(row, widths), widths), " "))
	}
}

// tableRow formats one object's cells.
func tableRow(m map[string]any, columns []string, complete bool) []string {
	cells := make([]string, len(columns))
	// Missing fields show as a dash.
	for i, column := range columns {
		cells[i] = truncate(fieldText(column, m[column], complete), maxCellWidth)
	}
	return cells
}

// columnWidths finds each column's widest cell.
func columnWidths(rows [][]string) []int {
	widths := make([]int, len(rows[0]))
	// Every row can widen a column.
	for _, row := range rows {
		// Measure runes so non-ASCII names still align.
		for i, cell := range row {
			widths[i] = max(widths[i], utf8.RuneCountInString(cell))
		}
	}
	return widths
}

// padRow joins cells with two-space gutters.
func padRow(row []string, widths []int) string {
	var b strings.Builder
	// Pad each cell to its column width.
	for i, cell := range row {
		b.WriteString(cell + strings.Repeat(" ", max(0, widths[i]-utf8.RuneCountInString(cell))+2))
	}
	return b.String()
}

// tableColumns picks primitive columns shared by uniform objects, or none when a table would mislead.
func tableColumns(items []any) []string {
	counts := map[string]int{}
	// Count primitive fields; any non-object item rules out a table.
	for _, item := range items {
		m, ok := item.(map[string]any)
		// Mixed lists are printed as entries.
		if !ok {
			return nil
		}
		countPrimitiveFields(m, counts)
	}
	ordered := humanKeysFrom(counts)
	// When all distinct scalar fields already fit the column budget, keep sparse columns like owner or swarm.
	if len(ordered) <= maxTableColumns {
		return ordered
	}
	return selectDenseColumns(ordered, counts, len(items))
}

// selectDenseColumns keeps fields present on at least half the rows, capped at maxTableColumns.
func selectDenseColumns(ordered []string, counts map[string]int, total int) []string {
	columns := []string{}
	// Prioritize fields populated across most rows so sparse columns do not crowd out core fields.
	for _, key := range ordered {
		// A column must appear on at least half the rows.
		if counts[key]*2 >= total && len(columns) < maxTableColumns {
			columns = append(columns, key)
		}
	}
	return columns
}

// countPrimitiveFields tallies non-empty primitive fields of one row.
func countPrimitiveFields(m map[string]any, counts map[string]int) {
	// Only one-line values can sit in a table cell.
	for key, value := range m {
		// Nested and empty values are left out of tables.
		if isPrimitive(value) && value != nil && value != "" {
			counts[key]++
		}
	}
}

// entryTitle names a bullet entry by its most identifying field and returns that key.
func entryTitle(m map[string]any) (string, string) {
	// The first available priority field is the title.
	for _, key := range humanPriority {
		// Only plain values make a readable title.
		if value, ok := m[key]; ok && isPrimitive(value) && value != nil && value != "" {
			return inlineText(value), key
		}
	}
	return "Item", ""
}

// visible reports whether a field should be printed.
func (h humanWriter) visible(v any) bool {
	// Complete reviews show every field, including empty ones.
	if h.complete {
		return true
	}
	return !emptyValue(v)
}

// emptyValue reports values that carry no information for a reader.
func emptyValue(v any) bool {
	// Each container type has its own notion of empty.
	switch t := v.(type) {
	case nil: // Absent values.
		return true
	case string: // Empty text.
		return t == ""
	case []any: // Empty lists.
		return len(t) == 0
	case map[string]any: // Empty objects.
		return len(t) == 0
	}
	return false
}

// inlineValue reports values that fit cleanly on a single label line.
func inlineValue(v any) bool {
	// Short primitive lists join onto one line; long lists expand into readable bullets.
	if items, ok := v.([]any); ok {
		return len(items) == 0 || (allPrimitive(items) && len(items) <= maxInlineListItems && utf8.RuneCountInString(inlineText(items)) <= maxInlineListWidth)
	}
	// Empty objects in complete reviews print as "None" on one line.
	if m, ok := v.(map[string]any); ok {
		return len(m) == 0
	}
	return true
}

// fieldText formats one field value, turning Unix-millisecond *At timestamps into UTC dates in human mode.
func fieldText(key string, v any, complete bool) string {
	// Format epoch-millisecond timestamps readably outside exact hardware-approval reviews.
	if !complete {
		// Convert plausible Unix-ms timestamps on *At fields into UTC text.
		if formatted, ok := formatTimestampField(key, v); ok {
			return formatted
		}
	}
	return inlineText(v)
}

// formatTimestampField converts plausible Unix-millisecond *At numbers into UTC timestamps.
func formatTimestampField(key string, v any) (string, bool) {
	// Only format fields whose name follows the *At timestamp convention.
	if !strings.HasSuffix(key, "At") && !strings.HasSuffix(key, "_at") {
		return "", false
	}
	num, ok := v.(json.Number)
	// Non-numeric timestamps such as RFC3339 strings pass through unchanged.
	if !ok {
		return "", false
	}
	ms, err := num.Int64()
	// Restrict conversion to realistic Unix millisecond timestamps (years 2001..2286).
	if err != nil || ms < 1_000_000_000_000 || ms > 9_999_999_999_999 {
		return "", false
	}
	return time.UnixMilli(ms).UTC().Format("2006-01-02 15:04:05 UTC"), true
}

// inlineText formats a primitive or primitive list for one line.
func inlineText(v any) string {
	// Lists join with commas; empty lists read as None.
	if items, ok := v.([]any); ok {
		// Empty lists say so explicitly.
		if len(items) == 0 {
			return "None"
		}
		values := make([]string, len(items))
		// Each element uses scalar formatting.
		for i, item := range items {
			values[i] = humanScalar(item)
		}
		return strings.Join(values, ", ")
	}
	// Empty objects only reach here in complete reviews.
	if _, ok := v.(map[string]any); ok {
		return "None"
	}
	return humanScalar(v)
}

// humanScalar formats one primitive safely for a terminal.
func humanScalar(v any) string {
	// Each primitive kind has a reader-friendly spelling.
	switch t := v.(type) {
	case nil: // Absent values.
		return "-"
	case bool: // Yes/no reads better than true/false.
		return map[bool]string{true: "yes", false: "no"}[t]
	case json.Number: // Numbers print as received.
		return t.String()
	case string: // Text is escaped so it cannot control the terminal.
		return terminalSafe(t)
	}
	return terminalSafe(fmt.Sprint(v))
}

// terminalSafe escapes control and bidirectional-override characters so values cannot spoof the display.
func terminalSafe(s string) string {
	var b strings.Builder
	// Inspect each rune; ordinary text passes through unchanged.
	for _, r := range s {
		// Control and bidi formatting runes are shown as visible escapes.
		if unsafeRune(r) {
			b.WriteString(escapeRune(r))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// unsafeRune reports runes that could move the cursor, recolor output or reorder text.
func unsafeRune(r rune) bool {
	return unicode.IsControl(r) || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) || r == 0x200e || r == 0x200f
}

// escapeRune renders one unsafe rune visibly.
func escapeRune(r rune) string {
	// Common whitespace controls keep their familiar escapes.
	switch r {
	case '\n': // Newline.
		return `\n`
	case '\r': // Carriage return.
		return `\r`
	case '\t': // Tab.
		return `\t`
	}
	return fmt.Sprintf(`\u%04x`, r)
}

// truncate shortens long cells with an ellipsis.
func truncate(s string, limit int) string {
	// Short values print in full.
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	// Preserve at least one character plus ellipsis for tiny bounds.
	if limit <= 1 {
		return "…"
	}
	return string([]rune(s)[:limit-1]) + "…"
}

// humanKeys orders an object's keys: identifying fields first, then alphabetical.
func humanKeys(m map[string]any) []string {
	counts := map[string]int{}
	// Reuse the shared ordering over the object's keys.
	for key := range m {
		counts[key] = 1
	}
	return humanKeysFrom(counts)
}

// humanKeysFrom orders keys by priority, then alphabetically.
func humanKeysFrom(set map[string]int) []string {
	rank := map[string]int{}
	// Earlier priority fields sort first.
	for i, key := range humanPriority {
		rank[key] = i - len(humanPriority)
	}
	keys := make([]string, 0, len(set))
	// Collect keys before sorting.
	for key := range set {
		keys = append(keys, key)
	}
	// Sort by priority rank, then alphabetically.
	sort.Slice(keys, func(i, j int) bool {
		// Priority rank wins; ties fall back to alphabetical order.
		if rank[keys[i]] != rank[keys[j]] {
			return rank[keys[i]] < rank[keys[j]]
		}
		return keys[i] < keys[j]
	})
	return keys
}

// humanLabel turns camelCase, kebab-case or snake_case keys into sentence-case labels.
func humanLabel(key string) string {
	words := splitWords(terminalSafe(key))
	// Keep acronyms upper case and lower-case the rest.
	for i, word := range words {
		lower := strings.ToLower(word)
		// Known abbreviations keep their usual spelling.
		if acronym, ok := humanAcronyms[lower]; ok {
			words[i] = acronym
			continue
		}
		words[i] = lower
	}
	// Capitalize the first word of the label.
	if len(words) > 0 && words[0] == strings.ToLower(words[0]) {
		first := []rune(words[0])
		first[0] = unicode.ToUpper(first[0])
		words[0] = string(first)
	}
	return strings.Join(words, " ")
}

// splitWords breaks a key at separators and lower-to-upper case changes.
func splitWords(key string) []string {
	words := []string{}
	current := []rune{}
	var previous rune
	// Walk runes, cutting at separators and camelCase boundaries.
	for _, r := range key {
		boundary := wordSeparator(r)
		// A new word starts after a separator or at a lower-to-upper change.
		if (boundary || camelBoundary(previous, r)) && len(current) > 0 {
			words, current = append(words, string(current)), []rune{}
		}
		// Separators themselves are dropped.
		if !boundary {
			current = append(current, r)
		}
		previous = r
	}
	// Keep the final word.
	if len(current) > 0 {
		words = append(words, string(current))
	}
	return words
}

// wordSeparator reports characters that separate words in keys.
func wordSeparator(r rune) bool { return r == '-' || r == '_' || r == ' ' || r == '.' }

// camelBoundary reports a lower-to-upper case change, as in imageDigest.
func camelBoundary(previous, r rune) bool { return unicode.IsUpper(r) && unicode.IsLower(previous) }
