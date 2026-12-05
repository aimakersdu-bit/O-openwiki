package scheduler

import (
	"encoding/json"
	"regexp"
	"strings"
)

// V090BuildTelemetry summarizes page-level update metrics extracted from OpenWiki v0.9.0 CLI output.
type V090BuildTelemetry struct {
	Status        string `json:"status"` // "noop" | "updated" | "partial" | ""
	Mode          string `json:"mode"`   // "init" | "update" | ""
	PagesUpdated  int    `json:"pages_updated"`
	PagesDeferred int    `json:"pages_deferred"`
	PagesDeleted  int    `json:"pages_deleted"`
	IsNoop        bool   `json:"is_noop"`
}

var (
	runSummaryRegex   = regexp.MustCompile(`OPENWIKI_RUN_SUMMARY\s+(\{[^\n]+\})`)
	singlePageRegex   = regexp.MustCompile(`Documenting page \d+ of \d+\s+·\s+(/openwiki/[^\s]+)`)
	inFlightPageRegex = regexp.MustCompile(`(/openwiki/[^\s,]+\.md)`)
	deferredPageRegex = regexp.MustCompile(`Deferred\s+(/openwiki/[^\s]+)\s+due to`)
)

// ParseV090BuildTelemetry parses structured OPENWIKI_RUN_SUMMARY JSON first, falling back to
// real v0.9.0 CLI progress lines (both sequential and concurrent formats).
func ParseV090BuildTelemetry(logContent string) V090BuildTelemetry {
	var tel V090BuildTelemetry
	if matches := runSummaryRegex.FindAllStringSubmatch(logContent, -1); len(matches) > 0 {
		last := matches[len(matches)-1]
		if len(last) >= 2 && json.Unmarshal([]byte(last[1]), &tel) == nil {
			tel.IsNoop = (tel.Status == "noop")
			return tel
		}
	}

	updatedPages := make(map[string]bool)
	for _, m := range singlePageRegex.FindAllStringSubmatch(logContent, -1) {
		if len(m) >= 2 {
			updatedPages[m[1]] = true
		}
	}
	for _, line := range strings.Split(logContent, "\n") {
		if strings.Contains(line, "in flight:") {
			for _, m := range inFlightPageRegex.FindAllStringSubmatch(line, -1) {
				if len(m) >= 2 {
					updatedPages[m[1]] = true
				}
			}
		}
	}

	deferredPages := make(map[string]bool)
	for _, m := range deferredPageRegex.FindAllStringSubmatch(logContent, -1) {
		if len(m) >= 2 {
			deferredPages[m[1]] = true
			delete(updatedPages, m[1])
		}
	}

	tel.PagesUpdated = len(updatedPages)
	tel.PagesDeferred = len(deferredPages)
	if tel.PagesUpdated == 0 && tel.PagesDeferred == 0 &&
		(strings.Contains(logContent, "Repository wiki is already current") ||
			strings.Contains(logContent, "Repository wiki needs no changes")) {
		tel.IsNoop = true
		tel.Status = "noop"
	} else if tel.PagesDeferred > 0 {
		tel.Status = "partial"
	} else if tel.PagesUpdated > 0 {
		tel.Status = "updated"
	}
	return tel
}

