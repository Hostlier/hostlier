package cli

import (
	"maps"
	"sort"
	"strings"
	"unicode/utf8"
)

// recordMapSections names JSON object fields whose keys are resource identifiers rather than schema labels.
var recordMapSections = map[string]bool{
	"servers": true, "ssh": true, "hosts": true, "authorizations": true,
	"policies": true, "points": true, "backups": true, "connections": true,
	"jobs": true, "keys": true, "secrets": true, "clients": true,
	"swarms": true, "tunnels": true, "packages": true, "workflows": true,
	"apps": true, "applications": true, "resources": true, "endpoints": true,
	"sidecars": true, "dependencies": true, "exports": true, "secretRefs": true,
	"memorySources": true, "collectors": true, "presets": true, "resourceRefs": true,
}

// isCollectionSection reports whether a nested field holds a list or named record map and returns its size.
func isCollectionSection(key string, v any, complete bool) (int, bool) {
	// Non-inline lists become counted sections.
	if items, ok := v.([]any); ok && len(items) > 0 && !inlineValue(items) {
		return len(items), true
	}
	// Maps of named records become counted sections too.
	if m, ok := v.(map[string]any); ok && isRecordMap(key, m, complete) {
		return len(m), true
	}
	return 0, false
}

// isIdentifierMap reports whether a map's keys are exact identifiers (such as preset names) that must not be humanized.
func isIdentifierMap(sectionKey string, m map[string]any) bool {
	return len(m) > 0 && recordMapSections[sectionKey]
}

// isRecordMap reports whether m maps entity identifiers to record objects rather than representing one config struct.
func isRecordMap(sectionKey string, m map[string]any, complete bool) bool {
	// Empty maps have no records to separate.
	if len(m) == 0 {
		return false
	}
	// Every entry must be a record object (and non-empty outside complete reviews).
	for _, value := range m {
		child, ok := value.(map[string]any)
		// Any scalar or slice member rules out a pure record map.
		if !ok || (!complete && len(child) == 0) {
			return false
		}
	}
	// Known collection names stay formatted as record maps even when only one record is present.
	if recordMapSections[sectionKey] {
		return true
	}
	return len(m) >= 2 && recordMapsShareField(m)
}

// recordMapsShareField reports whether at least two child objects share a schema field name.
func recordMapsShareField(m map[string]any) bool {
	seen := map[string]bool{}
	// Homogeneous maps of records share at least one field across entries.
	for _, value := range m {
		// Record every field seen in this child map.
		for field := range value.(map[string]any) {
			// A shared field across two entries confirms a homogeneous record collection.
			if seen[field] {
				return true
			}
			seen[field] = true
		}
	}
	return false
}

// activeCollectionKey returns the selected item identifier when a parent object names the active entry.
func activeCollectionKey(parent map[string]any, sectionKey string) string {
	// Server profile lists highlight the currently selected master profile.
	if sectionKey == "servers" {
		active, _ := parent["current"].(string)
		return active
	}
	// Enrolled host lists highlight the currently selected box when present.
	if sectionKey == "hosts" {
		active, _ := parent["currentHost"].(string)
		return active
	}
	return ""
}

// sortedMapKeys returns map keys in exact lexicographical order without humanizing them.
func sortedMapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	// Collect exact keys before sorting.
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// recordMap renders a map of named records as a compact table when flat, or as clearly separated cards otherwise.
func (h humanWriter) recordMap(m map[string]any, depth int, activeKey string) {
	keys := sortedMapKeys(m)
	// Render flat compact maps (such as hosts or ssh connections) as aligned tables outside complete reviews.
	if !h.complete && canTableRecordMap(m, keys) {
		rows := recordMapTableRows(m, keys, activeKey)
		// Only use table mode when columns resolve cleanly.
		if columns := tableColumns(rows); len(columns) > 0 {
			h.table(rows, columns, depth)
			return
		}
	}
	h.recordCards(m, keys, depth, activeKey)
}

// canTableRecordMap reports whether all entries in m are flat records fitting within the column budget.
func canTableRecordMap(m map[string]any, keys []string) bool {
	fields := map[string]bool{}
	needsNameColumn := false
	// Reject nested child objects or overly wide records so nothing is hidden by a table.
	for _, key := range keys {
		child := m[key].(map[string]any)
		// Complex records with nested sections read better as separated cards.
		if !collectFlatRecordFields(child, fields) {
			return false
		}
		// Track whether we must synthesize a leading name column for the map key.
		if !recordKeyMatchesField(child, key) {
			needsNameColumn = true
		}
	}
	total := len(fields)
	// Account for a synthetic name column when records do not repeat the map key.
	if needsNameColumn && !fields["name"] {
		total++
	}
	return total > 0 && total <= maxTableColumns
}

// collectFlatRecordFields records visible scalar fields and returns false if any nested section is present.
func collectFlatRecordFields(child map[string]any, fields map[string]bool) bool {
	// Inspect every non-empty field in one record.
	for k, v := range child {
		// Ignore absent values that would be hidden anyway.
		if emptyValue(v) {
			continue
		}
		// Nested objects or non-primitive lists require card layout rather than a flat table.
		if !isPrimitive(v) {
			return false
		}
		fields[k] = true
	}
	return true
}

// recordKeyMatchesField reports whether child already carries its exact map key in name or id.
func recordKeyMatchesField(child map[string]any, key string) bool {
	name, _ := child["name"].(string)
	id, _ := child["id"].(string)
	return name == key || id == key
}

// recordMapTableRows turns a flat record map into table rows preserving each exact map key.
func recordMapTableRows(m map[string]any, keys []string, activeKey string) []any {
	rows := make([]any, 0, len(keys))
	// Build one shallow-copied row per map entry so caller data is never mutated.
	for _, key := range keys {
		row := maps.Clone(m[key].(map[string]any))
		// Inject the exact map key as the leading name column when the record omits it.
		if !recordKeyMatchesField(row, key) {
			display := key
			// Mark the active selection when the parent object names one.
			if activeKey != "" && key == activeKey {
				display += " *"
			}
			row["name"] = display
		}
		rows = append(rows, row)
	}
	return rows
}

// recordCards prints each named record under a bracketed exact-key header separated by blank lines.
func (h humanWriter) recordCards(m map[string]any, keys []string, depth int, activeKey string) {
	// Print each record with an explicit blank line separating consecutive entries.
	for i, key := range keys {
		// Insert a blank line between sibling record cards so boundaries are immediately visible.
		if i > 0 {
			h.blankLine()
		}
		header := "[" + terminalSafe(key) + "]"
		// Highlight the currently active server or host right on its card banner.
		if activeKey != "" && key == activeKey {
			header += " (current)"
		}
		h.text(depth, header)
		child := m[key].(map[string]any)
		skipKey := redundantCardKey(child, key, h.complete)
		h.object(child, depth+1, skipKey, false)
	}
}

// redundantCardKey hides a child's name or id field when it verbatim duplicates the card header.
func redundantCardKey(child map[string]any, key string, complete bool) string {
	// Complete reviews always keep every field visible.
	if complete {
		return ""
	}
	// Omit redundant name field when other fields remain visible.
	if name, _ := child["name"].(string); name == key && hasOtherVisibleField(child, "name") {
		return "name"
	}
	// Omit redundant id field when other fields remain visible.
	if id, _ := child["id"].(string); id == key && hasOtherVisibleField(child, "id") {
		return "id"
	}
	return ""
}

// redundantHeaderKey hides an entry's title field when it already appears in the bullet header.
func redundantHeaderKey(child map[string]any, titleKey, title string, complete bool) string {
	// Complete reviews and synthetic titles keep all fields.
	if complete || titleKey == "" || title == "Item" {
		return ""
	}
	// Keep the field if it is the only visible property of the object.
	if !hasOtherVisibleField(child, titleKey) {
		return ""
	}
	return titleKey
}

// hasOtherVisibleField reports whether child contains at least one visible field other than skipKey.
func hasOtherVisibleField(child map[string]any, skipKey string) bool {
	// Scan remaining keys for any non-empty value.
	for k, v := range child {
		// Any other visible field lets us safely omit the duplicated header key.
		if k != skipKey && !emptyValue(v) {
			return true
		}
	}
	return false
}

// dividerRow builds dashed underline cells matching each column's fitted width.
func dividerRow(widths []int) []string {
	row := make([]string, len(widths))
	// Underline each header across its full column width.
	for i, w := range widths {
		row[i] = strings.Repeat("-", max(1, w))
	}
	return row
}

// fitColumnWidths caps overly wide tables to maxTableWidth by shrinking the widest columns first.
func fitColumnWidths(rows [][]string, depth int) []int {
	widths := columnWidths(rows)
	budget := maxTableWidth - depth*2 - max(0, len(widths)-1)*2
	// Keep natural widths whenever the entire table already fits on an ordinary terminal.
	if sumInts(widths) <= budget {
		return widths
	}
	floors := columnFloors(rows[0])
	// Trim one rune at a time from the widest column still above its floor until the table fits.
	for sumInts(widths) > budget {
		widest := widestShrinkableColumn(widths, floors)
		// Stop once every column has reached its readability floor.
		if widest < 0 {
			break
		}
		widths[widest]--
	}
	return widths
}

// columnFloors ensures headers remain intact and values stay legible when shrinking wide tables.
func columnFloors(header []string) []int {
	floors := make([]int, len(header))
	// Never shrink a column narrower than its header or the minimum readable cell width.
	for i, cell := range header {
		floors[i] = max(utf8.RuneCountInString(cell), minTableCellWidth)
	}
	return floors
}

// widestShrinkableColumn returns the index of the widest column still above its floor, or -1 if none.
func widestShrinkableColumn(widths, floors []int) int {
	best := -1
	// Pick the widest shrinkable column so wide digest/key columns compress before short labels.
	for i, w := range widths {
		// Skip columns already at or below their minimum readable width.
		if w <= floors[i] {
			continue
		}
		// Track the largest column width found so far.
		if best < 0 || w > widths[best] {
			best = i
		}
	}
	return best
}

// truncateRow clips each cell to its fitted column width.
func truncateRow(row []string, widths []int) []string {
	out := make([]string, len(row))
	// Apply per-column width bounds cleanly.
	for i, cell := range row {
		out[i] = truncate(cell, widths[i])
	}
	return out
}

// sumInts returns the sum of a slice of non-negative widths.
func sumInts(values []int) int {
	total := 0
	// Accumulate column widths.
	for _, v := range values {
		total += v
	}
	return total
}
