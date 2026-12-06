package knowledge

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"
	"unicode"
)

const (
	// MaxSingleUploadBytes caps a single uploaded knowledge document at 2 MiB.
	MaxSingleUploadBytes = 2 * 1024 * 1024
	// MaxBatchUploadFiles caps a single batch upload at 100 files.
	MaxBatchUploadFiles = 100
)

// StaticFrontmatter holds governance and watch metadata parsed from a knowledge document's YAML frontmatter.
type StaticFrontmatter struct {
	Title            string
	Owner            string
	Status           string
	ReviewCycleDays  int
	LastReviewedAt   string
	WatchMode        string
	WatchRepos       []string
	WatchPaths       []string
	WatchDynamicDocs bool
}

// EncodeRepoScopeKey encodes a multi-segment repository ID (e.g. "bxbank/DEO/xone-auth")
// into a filesystem- and URL-safe scope key ("bxbank__DEO__xone-auth").
func EncodeRepoScopeKey(repoID string) string {
	trimmed := strings.Trim(strings.TrimSpace(repoID), "/")
	return strings.ReplaceAll(trimmed, "/", "__")
}

// DecodeRepoScopeKey decodes an encoded repository scope key back into a slash-separated repo ID.
func DecodeRepoScopeKey(encoded string) string {
	trimmed := strings.TrimSpace(encoded)
	return strings.ReplaceAll(trimmed, "__", "/")
}

// ComputeDocID returns a deterministic 24-character hex identifier derived from scopeType, scopeID, and relPath.
func ComputeDocID(scopeType, scopeID, relPath string) string {
	sum := sha256.Sum256([]byte(scopeType + "|" + scopeID + "|" + relPath))
	return hex.EncodeToString(sum[:])[:24]
}

// SanitizeRelPath validates and normalizes a relative document path.
// It rejects empty paths, leading slashes, backslashes, control characters, and ".." traversal segments.
func SanitizeRelPath(p string) (string, error) {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return "", errors.New("relative path must not be empty")
	}
	if strings.HasPrefix(trimmed, "/") {
		return "", errors.New("relative path must not start with '/'")
	}
	if strings.Contains(trimmed, "\\") {
		return "", errors.New("relative path must not contain backslashes")
	}
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			return "", errors.New("relative path must not contain control characters")
		}
	}
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == ".." {
			return "", errors.New("relative path must not contain '..' segments")
		}
	}
	cleaned := path.Clean(trimmed)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", errors.New("invalid relative path")
	}
	return cleaned, nil
}

// ParseFrontmatter extracts a leading YAML frontmatter block ("--- ... ---") from raw,
// applies governance defaults, and returns the parsed metadata alongside the document body.
func ParseFrontmatter(raw, filename string) (StaticFrontmatter, string) {
	fm := StaticFrontmatter{}
	body := raw

	if yamlBlock, rest, ok := splitFrontmatter(raw); ok {
		parseYAMLBlock(yamlBlock, &fm)
		body = rest
	}

	if strings.TrimSpace(fm.Title) == "" {
		if heading := firstMarkdownHeading(body); heading != "" {
			fm.Title = heading
		} else {
			fm.Title = filenameStem(filename)
		}
	}
	if strings.TrimSpace(fm.Status) == "" {
		fm.Status = "approved"
	}
	if fm.ReviewCycleDays <= 0 {
		fm.ReviewCycleDays = 90
	}
	if strings.TrimSpace(fm.WatchMode) == "" {
		fm.WatchMode = "auto"
	}

	return fm, body
}

// RenderFrontmatter serializes fm as a YAML frontmatter block prepended to body.
func RenderFrontmatter(fm StaticFrontmatter, body string) string {
	var b strings.Builder
	b.WriteString("---\n")
	if fm.Title != "" {
		b.WriteString("title: ")
		b.WriteString(formatYAMLScalar(fm.Title))
		b.WriteByte('\n')
	}
	if fm.Owner != "" {
		b.WriteString("owner: ")
		b.WriteString(formatYAMLScalar(fm.Owner))
		b.WriteByte('\n')
	}
	if fm.Status != "" {
		b.WriteString("status: ")
		b.WriteString(formatYAMLScalar(fm.Status))
		b.WriteByte('\n')
	}
	if fm.ReviewCycleDays > 0 {
		fmt.Fprintf(&b, "review_cycle_days: %d\n", fm.ReviewCycleDays)
	}
	if fm.LastReviewedAt != "" {
		b.WriteString("last_reviewed_at: ")
		b.WriteString(formatYAMLScalar(fm.LastReviewedAt))
		b.WriteByte('\n')
	}
	if fm.WatchMode != "" {
		b.WriteString("watch_mode: ")
		b.WriteString(formatYAMLScalar(fm.WatchMode))
		b.WriteByte('\n')
	}
	if len(fm.WatchRepos) > 0 {
		b.WriteString("watch_repos:\n")
		for _, r := range fm.WatchRepos {
			b.WriteString("  - ")
			b.WriteString(formatYAMLScalar(r))
			b.WriteByte('\n')
		}
	}
	if len(fm.WatchPaths) > 0 {
		b.WriteString("watch_paths:\n")
		for _, p := range fm.WatchPaths {
			b.WriteString("  - ")
			b.WriteString(formatYAMLScalar(p))
			b.WriteByte('\n')
		}
	}
	if fm.WatchDynamicDocs {
		b.WriteString("watch_dynamic_docs: true\n")
	}
	b.WriteString("---\n")
	b.WriteString(strings.TrimLeft(body, "\r\n"))
	return b.String()
}

// EnsureFrontmatter parses raw, fills in defaultOwner if owner is unset, and renders the normalized document.
func EnsureFrontmatter(raw, filename, defaultOwner string) string {
	fm, body := ParseFrontmatter(raw, filename)
	if strings.TrimSpace(fm.Owner) == "" && strings.TrimSpace(defaultOwner) != "" {
		fm.Owner = strings.TrimSpace(defaultOwner)
	}
	return RenderFrontmatter(fm, body)
}

// StampReviewedAt updates last_reviewed_at, sets status to "approved", and optionally updates owner.
func StampReviewedAt(raw, filename, dateStr, reviewer string) string {
	fm, body := ParseFrontmatter(raw, filename)
	fm.LastReviewedAt = strings.TrimSpace(dateStr)
	fm.Status = "approved"
	if strings.TrimSpace(reviewer) != "" {
		fm.Owner = strings.TrimSpace(reviewer)
	}
	return RenderFrontmatter(fm, body)
}

func splitFrontmatter(raw string) (yamlBlock string, body string, ok bool) {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	if !strings.HasPrefix(normalized, "---\n") {
		return "", raw, false
	}
	rest := normalized[len("---\n"):]
	idx := strings.Index(rest, "\n---\n")
	if idx >= 0 {
		return rest[:idx], rest[idx+len("\n---\n"):], true
	}
	if strings.HasSuffix(rest, "\n---") {
		return rest[:len(rest)-len("\n---")], "", true
	}
	return "", raw, false
}

func parseYAMLBlock(block string, fm *StaticFrontmatter) {
	var currentListKey string
	for _, line := range strings.Split(block, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "- ") && currentListKey != "" {
			item := unquoteYAML(strings.TrimSpace(trimmed[2:]))
			if item != "" {
				appendListField(fm, currentListKey, item)
			}
			continue
		}

		colonIdx := strings.IndexByte(trimmed, ':')
		if colonIdx <= 0 {
			currentListKey = ""
			continue
		}
		key := strings.TrimSpace(trimmed[:colonIdx])
		val := strings.TrimSpace(trimmed[colonIdx+1:])
		currentListKey = ""

		if val == "" {
			if key == "watch_repos" || key == "watch_paths" {
				currentListKey = key
			}
			continue
		}

		switch key {
		case "title":
			fm.Title = unquoteYAML(val)
		case "owner":
			fm.Owner = unquoteYAML(val)
		case "status":
			fm.Status = unquoteYAML(val)
		case "review_cycle_days":
			if n, err := strconv.Atoi(unquoteYAML(val)); err == nil {
				fm.ReviewCycleDays = n
			}
		case "last_reviewed_at":
			fm.LastReviewedAt = unquoteYAML(val)
		case "watch_mode":
			fm.WatchMode = unquoteYAML(val)
		case "watch_repos":
			fm.WatchRepos = parseInlineYAMLList(val)
		case "watch_paths":
			fm.WatchPaths = parseInlineYAMLList(val)
		case "watch_dynamic_docs":
			fm.WatchDynamicDocs = strings.EqualFold(unquoteYAML(val), "true")
		}
	}
}

func appendListField(fm *StaticFrontmatter, key, item string) {
	switch key {
	case "watch_repos":
		fm.WatchRepos = append(fm.WatchRepos, item)
	case "watch_paths":
		fm.WatchPaths = append(fm.WatchPaths, item)
	}
}

func parseInlineYAMLList(val string) []string {
	if !strings.HasPrefix(val, "[") || !strings.HasSuffix(val, "]") {
		item := unquoteYAML(val)
		if item == "" {
			return nil
		}
		return []string{item}
	}
	inner := strings.TrimSpace(val[1 : len(val)-1])
	if inner == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(inner, ",") {
		item := unquoteYAML(strings.TrimSpace(part))
		if item != "" {
			out = append(out, item)
		}
	}
	return out
}

func unquoteYAML(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}

func formatYAMLScalar(s string) string {
	if strings.ContainsAny(s, ":#\n\"'") || strings.TrimSpace(s) != s {
		return strconv.Quote(s)
	}
	return s
}

func firstMarkdownHeading(body string) string {
	for _, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "# ") {
			return strings.TrimSpace(trimmed[2:])
		}
	}
	return ""
}

func filenameStem(filename string) string {
	base := path.Base(strings.TrimSpace(filename))
	if base == "." || base == "/" || base == "" {
		return ""
	}
	ext := path.Ext(base)
	return strings.TrimSuffix(base, ext)
}
