package cli

import (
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

// maxShallowFields limits how many scalar fields a nested sub-object may have to flatten into a table.
const maxShallowFields = 3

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

// recordMap renders a named record map as a responsive table when it fits, or as spaced cards otherwise.
func (h humanWriter) recordMap(m map[string]any, depth int, activeKey string) {
	keys := sortedMapKeys(m)
	// Outside complete reviews, prefer a responsive table whenever records flatten and fit the viewport.
	if !h.complete {
		// Switch back to vertical cards automatically when the viewport is too narrow or records have too many fields.
		if rows, columns, ok := prepareRecordMapTable(m, keys, activeKey, viewportColumns(h.width)); ok {
			tableRows := buildTableRows(rows, columns, false, viewportCellCap(h.width))
			// Only draw the table when every column fits readably inside the active terminal width.
			if widths, fits := fitTableWidths(tableRows, depth, h.width); fits {
				h.writeTable(tableRows, widths, depth)
				return
			}
		}
	}
	h.recordCards(m, keys, depth, activeKey)
}

// prepareRecordMapTable flattens shallow sub-objects (such as enrollment) and checks column budget eligibility.
func prepareRecordMapTable(m map[string]any, keys []string, activeKey string, maxCols int) ([]any, []string, bool) {
	rows := make([]any, 0, len(keys))
	fields := map[string]bool{}
	// Flatten each record and reject entries with deep nesting or colliding fields.
	for _, key := range keys {
		flat, ok := flattenRecordForTable(m[key].(map[string]any), key, activeKey)
		// Deeply nested records belong in vertical cards rather than a flat table.
		if !ok {
			return nil, nil, false
		}
		// Track all visible flattened fields to ensure no data is silently dropped.
		for field := range flat {
			fields[field] = true
		}
		rows = append(rows, flat)
	}
	// Fall back to full vertical cards when records have more fields than this viewport's column budget.
	if len(fields) == 0 || len(fields) > maxCols {
		return nil, nil, false
	}
	columns := tableColumns(rows, maxCols)
	return rows, columns, len(columns) > 0
}

// flattenRecordForTable copies scalar fields and promotes small flat sub-objects (<= 3 scalar fields).
func flattenRecordForTable(child map[string]any, key, activeKey string) (map[string]any, bool) {
	flat := map[string]any{}
	// Promote scalar fields and small flat sub-objects; reject deep nesting or slices.
	for k, v := range child {
		// Skip empty fields that would be hidden anyway.
		if emptyValue(v) {
			continue
		}
		// Keep primitive fields verbatim.
		if isPrimitive(v) {
			flat[k] = v
			continue
		}
		// Promote small flat sub-objects (such as profile enrollment) when keys do not collide.
		if !promoteShallowSubObject(flat, v) {
			return nil, false
		}
	}
	annotateRecordKey(flat, key, activeKey)
	return flat, true
}

// promoteShallowSubObject merges a small flat map (<= maxShallowFields scalars) into dst without key collisions.
func promoteShallowSubObject(dst map[string]any, value any) bool {
	sub, ok := value.(map[string]any)
	// Reject non-map containers or oversized nested objects.
	if !ok || len(sub) > maxShallowFields {
		return false
	}
	// Verify every non-empty sub-field is a non-colliding primitive before merging.
	for k, v := range sub {
		// Ignore absent fields inside the sub-object.
		if emptyValue(v) {
			continue
		}
		// Reject nested sub-containers or colliding field names.
		if !isPrimitive(v) || dst[k] != nil {
			return false
		}
		dst[k] = v
	}
	return true
}

// annotateRecordKey preserves the exact map key in the name column and marks the active selection.
func annotateRecordKey(flat map[string]any, key, activeKey string) {
	display := key
	// Mark the currently selected server or host clearly on its table row.
	if activeKey != "" && key == activeKey {
		display += " (current)"
	}
	// Replace matching name/id or synthesize a leading name column so the exact key is never lost.
	if name, _ := flat["name"].(string); name == key {
		flat["name"] = display
		return
	}
	// Avoid creating a duplicate column when id already matches the map key.
	if id, _ := flat["id"].(string); id == key {
		flat["id"] = display
		return
	}
	flat["name"] = display
}

// allFlatRecords reports whether every list element is a flat object containing only primitives or short lists.
func allFlatRecords(items []any) bool {
	// Reject lists containing deeply nested objects so narrow-terminal cards stay concise.
	for _, item := range items {
		m, ok := item.(map[string]any)
		// Non-object items are not flat records.
		if !ok || !isFlatObject(m) {
			return false
		}
	}
	return true
}

// countDistinctFields counts all distinct non-empty fields across a list of objects.
func countDistinctFields(items []any) int {
	fields := map[string]bool{}
	// Collect every visible key present on any item in the slice.
	for _, item := range items {
		// Record non-empty fields of each object item.
		for k, v := range item.(map[string]any) {
			// Skip empty values that would not be displayed.
			if !emptyValue(v) {
				fields[k] = true
			}
		}
	}
	return len(fields)
}

// isFlatObject reports whether all visible fields in m fit on single lines.
func isFlatObject(m map[string]any) bool {
	// Any non-inline nested container rules out a flat object.
	for _, v := range m {
		// Empty values are hidden and do not add nesting.
		if emptyValue(v) {
			continue
		}
		// Nested maps or long arrays require summary projection on narrow viewports.
		if !inlineValue(v) {
			return false
		}
	}
	return true
}

// objectCards renders flat list items as underlined vertical cards separated by blank lines.
func (h humanWriter) objectCards(items []any, depth int) {
	// Print each item as an isolated card with an exact underlined title.
	for i, item := range items {
		// Separate sibling cards with a blank line.
		if i > 0 {
			h.blankLine()
		}
		m := item.(map[string]any)
		title, titleKey := entryTitle(m)
		h.writeCardHeader(depth, "["+title+"]")
		skipKey := redundantHeaderKey(m, titleKey, title, h.complete)
		h.object(m, depth+1, skipKey, false)
	}
}

// summaryCards renders rich list items (such as apps with nested specs) as concise narrow-viewport cards.
func (h humanWriter) summaryCards(items []any, columns []string, depth int) {
	// Print each item's selected summary columns as an underlined vertical card.
	for i, item := range items {
		// Separate sibling cards with a blank line.
		if i > 0 {
			h.blankLine()
		}
		m := item.(map[string]any)
		summary := map[string]any{}
		// Copy only the summary table columns so narrow panes never dump bulky nested specs.
		for _, col := range columns {
			// Retain present summary values verbatim.
			if value, ok := m[col]; ok {
				summary[col] = value
			}
		}
		title, titleKey := entryTitle(summary)
		h.writeCardHeader(depth, "["+title+"]")
		skipKey := redundantHeaderKey(summary, titleKey, title, h.complete)
		h.object(summary, depth+1, skipKey, false)
	}
}

// recordCards prints each named record under an underlined bracketed exact-key header separated by blank lines.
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
		h.writeCardHeader(depth, header)
		child := m[key].(map[string]any)
		skipKey := redundantCardKey(child, key, h.complete)
		h.object(child, depth+1, skipKey, false)
	}
}

// writeCardHeader prints a card banner with a matching dashed underline for unmistakable visual separation.
func (h humanWriter) writeCardHeader(depth int, title string) {
	h.text(depth, title)
	h.text(depth, strings.Repeat("-", utf8.RuneCountInString(title)))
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

// redundantHeaderKey hides an entry's title field when it already appears in the card or bullet header.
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

// fitTableWidths fits a table into viewportWidth, returning false when the terminal is too narrow for readable columns.
func fitTableWidths(rows [][]string, depth, viewportWidth int) ([]int, bool) {
	widths := columnWidths(rows)
	budget := viewportWidth - depth*2 - max(0, len(widths)-1)*tableGutter
	// Reject table mode immediately if gutters and indentation already consume the viewport.
	if budget <= 0 {
		return nil, false
	}
	// Keep natural untruncated widths whenever the table already fits cleanly.
	if sumInts(widths) <= budget {
		return widths, true
	}
	floors := columnFloors(rows[0], widths)
	// Switch to vertical cards instead of crushing columns below their readability floors.
	if sumInts(floors) > budget {
		return nil, false
	}
	return shrinkColumnsToBudget(widths, floors, budget), true
}

// shrinkColumnsToBudget trims the widest columns above their floors until total width fits budget.
func shrinkColumnsToBudget(widths, floors []int, budget int) []int {
	// Compress only the widest columns first so short identifiers stay completely intact.
	for sumInts(widths) > budget {
		widest := widestShrinkableColumn(widths, floors)
		// Stop once no column remains above its readability floor.
		if widest < 0 {
			break
		}
		widths[widest]--
	}
	return widths
}

// columnFloors keeps every header intact and every long column at least minTableCellWidth wide.
func columnFloors(header []string, natural []int) []int {
	floors := make([]int, len(header))
	// Short columns only need their natural width; long columns keep at least minTableCellWidth runes.
	for i, cell := range header {
		floors[i] = max(utf8.RuneCountInString(cell), min(natural[i], minTableCellWidth))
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
