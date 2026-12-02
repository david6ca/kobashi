package bridge

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"
)

type textRange struct{ start, end int }
type tomlTable struct {
	textRange
	provider string
}
type tomlAssignment struct {
	textRange
	key, value string
	table      *tomlTable
}
type tomlScan struct {
	tables      []*tomlTable
	assignments []*tomlAssignment
}

var localProviderPattern = regexp.MustCompile(`(?i)^https?://127\.0\.0\.1:\d+(?:/|$)`)

// Validate semantic constraints (including duplicate keys) before editing and
// before publishing. The syntax tree below supplies offsets, not formatting.
func validateCodexTOML(data []byte) error {
	var doc map[string]any
	return toml.Unmarshal([]byte(strings.TrimPrefix(string(data), "\ufeff")), &doc)
}

func scanToml(source string) tomlScan {
	var out tomlScan
	var parser unstable.Parser
	parser.Reset([]byte(source))
	var current *tomlTable
	for parser.NextExpression() {
		n := parser.Expression()
		keys := n.Key()
		keys.Next()
		first := keys.Node()
		start := strings.LastIndexByte(source[:first.Raw.Offset], '\n') + 1
		key := string(first.Data)
		if n.Kind != unstable.KeyValue {
			if current != nil {
				current.end = start
			}
			current = &tomlTable{textRange: textRange{start, len(source)}}
			if n.Kind == unstable.Table && key == "model_providers" && keys.Next() && keys.IsLast() {
				current.provider = string(keys.Node().Data)
			}
			out.tables = append(out.tables, current)
			continue
		}
		if !keys.IsLast() {
			continue
		}
		end := int(n.Raw.Offset + n.Raw.Length)
		if i := strings.IndexByte(source[end:], '\n'); i >= 0 {
			end += i + 1
		} else {
			end = len(source)
		}
		a := &tomlAssignment{textRange: textRange{start, end}, key: key, table: current}
		if n.Value().Kind == unstable.String {
			a.value = string(n.Value().Data)
		}
		out.assignments = append(out.assignments, a)
	}
	return out
}
func kobashiProvider(s string) bool { return s == "kobashi" || s == "copilot-bridge" }
func managedTable(scan tomlScan, t *tomlTable) bool {
	if !kobashiProvider(t.provider) {
		return false
	}
	for _, a := range scan.assignments {
		if a.table == t && a.key == "base_url" {
			return localProviderPattern.MatchString(a.value)
		}
	}
	return false
}
func managedConfig(source string) bool {
	source = strings.TrimPrefix(source, "\ufeff")
	scan := scanToml(source)
	for _, a := range scan.assignments {
		if a.table != nil || a.key != "model_provider" {
			continue
		}
		name := a.value
		for _, t := range scan.tables {
			if name == t.provider && managedTable(scan, t) {
				return true
			}
		}
	}
	return false
}
func removeRanges(source string, ranges []textRange) string {
	sort.Slice(ranges, func(i, j int) bool { return ranges[i].start < ranges[j].start })
	var out strings.Builder
	cursor := 0
	for _, r := range ranges {
		if r.start > cursor {
			out.WriteString(source[cursor:r.start])
		}
		if r.end > cursor {
			cursor = r.end
		}
	}
	out.WriteString(source[cursor:])
	return out.String()
}
func sourceParts(s string) (bom, body, newline string) {
	body, newline = s, "\n"
	if strings.HasPrefix(s, "\ufeff") {
		bom, body = "\ufeff", s[len("\ufeff"):]
	}
	if strings.Contains(body, "\r\n") {
		newline = "\r\n"
	}
	return
}
func hasRoot(scan tomlScan, key string) bool {
	for _, a := range scan.assignments {
		if a.table == nil && a.key == key {
			return true
		}
	}
	return false
}
func markedDefault(key, value string) string { return key + " = " + value + " # Kobashi default" }
func injectConfig(source string, port int, catalog string) string {
	bom, body, nl := sourceParts(source)
	scan := scanToml(body)
	ranges := []textRange{}
	for _, a := range scan.assignments {
		if a.table != nil {
			continue
		}
		text := strings.TrimSpace(body[a.start:a.end])
		if a.key == "model_provider" || (a.key == "base_url" && strings.Contains(a.value, "127.0.0.1")) ||
			text == markedDefault("model_context_window", "1000000") || text == markedDefault("model_auto_compact_token_limit", "900000") {
			ranges = append(ranges, a.textRange)
		}
	}
	for _, t := range scan.tables {
		if kobashiProvider(t.provider) {
			ranges = append(ranges, t.textRange)
		}
	}
	cleaned := removeRanges(body, ranges)
	cleanScan := scanToml(cleaned)
	offset := len(cleaned)
	if len(cleanScan.tables) > 0 {
		offset = cleanScan.tables[0].start
	}
	top := `model_provider = "kobashi"` + nl
	if catalog != "" && !hasRoot(cleanScan, "model_catalog_json") {
		top += markedDefault("model_catalog_json", string(jsonBytes(catalog))) + nl
	}
	prefix := top + cleaned[:offset]
	if !strings.HasSuffix(prefix, nl+nl) {
		if !strings.HasSuffix(prefix, nl) {
			prefix += nl
		}
		prefix += nl
	}
	// Codex gates account visibility on this flag; the explicit bearer still isolates inference auth.
	block := fmt.Sprintf("[model_providers.kobashi]%sname = \"ModelBridge\"%sbase_url = \"http://127.0.0.1:%d/v1\"%sexperimental_bearer_token = \"PROXY_MANAGED\"%srequires_openai_auth = true%swire_api = \"responses\"", nl, nl, port, nl, nl, nl)
	if offset < len(cleaned) {
		return bom + prefix + block + nl + nl + cleaned[offset:]
	}
	return bom + prefix + block + nl
}
func restoreConfig(live, backup, catalog string) string {
	bom, body, nl := sourceParts(live)
	if managedConfig(backup) {
		backup = ""
	}
	_, saved, _ := sourceParts(backup)
	scan, savedScan := scanToml(body), scanToml(saved)
	names := map[string]bool{}
	ranges := []textRange{}
	for _, t := range scan.tables {
		if managedTable(scan, t) {
			names[t.provider] = true
			ranges = append(ranges, t.textRange)
		}
	}
	defaults := map[string]string{"model_context_window": "1000000", "model_auto_compact_token_limit": "900000"}
	if catalog != "" {
		defaults["model_catalog_json"] = string(jsonBytes(catalog))
	}
	for _, a := range scan.assignments {
		if a.table != nil {
			continue
		}
		if a.key == "model_provider" && names[a.value] {
			ranges = append(ranges, a.textRange)
		}
		if v, ok := defaults[a.key]; ok && !hasRoot(savedScan, a.key) && strings.TrimSpace(body[a.start:a.end]) == markedDefault(a.key, v) {
			ranges = append(ranges, a.textRange)
		}
	}
	restored := removeRanges(body, ranges)
	resultScan := scanToml(restored)
	if !hasRoot(resultScan, "model_provider") {
		for _, a := range savedScan.assignments {
			if a.table == nil && a.key == "model_provider" {
				restored = strings.TrimRight(saved[a.start:a.end], "\r\n") + nl + restored
				break
			}
		}
	}
	resultScan = scanToml(restored)
	existing := map[string]bool{}
	for _, t := range resultScan.tables {
		existing[t.provider] = true
	}
	blocks := []string{}
	for _, t := range savedScan.tables {
		if kobashiProvider(t.provider) && !existing[t.provider] {
			blocks = append(blocks, strings.TrimRight(saved[t.start:t.end], "\r\n"))
		}
	}
	if len(blocks) > 0 {
		offset := len(restored)
		if len(resultScan.tables) > 0 {
			offset = resultScan.tables[0].start
		}
		prefix := restored[:offset]
		if prefix != "" && !strings.HasSuffix(prefix, nl+nl) {
			prefix = strings.TrimRight(prefix, "\r\n") + nl + nl
		}
		suffix := restored[offset:]
		restored = prefix + strings.Join(blocks, nl+nl) + nl
		if suffix != "" {
			restored += nl + suffix
		}
	}
	return bom + restored
}
