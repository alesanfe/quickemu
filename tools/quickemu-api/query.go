// query.go: pagination and VM-list filtering for the v1 read API.
package main

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// maxPageLimit bounds an explicit page size. The unpaginated legacy
// shape remains available to old clients; new clients opt into pages.
const maxPageLimit = 1000

type pageParams struct {
	limit   int
	offset  int
	enabled bool
}

// parsePageParams accepts limit=N&offset=M. limit=0 is not a valid
// page size: omitting limit means "no limit" for backwards-compatible
// callers, while offset may still discard leading rows.
func parsePageParams(q url.Values) (pageParams, error) {
	var p pageParams
	if _, present := q["limit"]; present {
		s := q.Get("limit")
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > maxPageLimit {
			return p, fmt.Errorf("limit must be an integer between 1 and %d", maxPageLimit)
		}
		p.limit = n
		p.enabled = true
	}
	if _, present := q["offset"]; present {
		s := q.Get("offset")
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 {
			return p, fmt.Errorf("offset must be a non-negative integer")
		}
		p.offset = n
		p.enabled = true
	}
	return p, nil
}

// paginateSlice applies the offset/limit window and returns the
// metadata block echoed under data.pagination. total is the filtered
// total before windowing, so clients can render page progress.
func paginateSlice[T any](all []T, p pageParams) ([]T, map[string]any) {
	total := len(all)
	out := all
	if p.enabled {
		switch {
		case p.offset >= total:
			out = []T{}
		default:
			out = out[p.offset:]
			if p.limit > 0 && len(out) > p.limit {
				out = out[:p.limit]
			}
		}
	}
	if out == nil {
		out = []T{}
	}
	returned := len(out)
	hasMore := false
	if p.offset < total {
		hasMore = p.offset+returned < total
	}
	return out, map[string]any{
		"total":    total,
		"offset":   p.offset,
		"limit":    p.limit,
		"returned": returned,
		"hasMore":  hasMore,
	}
}

func writeInvalidArgument(w http.ResponseWriter, msg string) {
	errData(w, 400, "INVALID_ARGUMENT", msg)
}

func queryActive(q url.Values, keys ...string) bool {
	for _, k := range keys {
		if _, ok := q[k]; ok {
			return true
		}
	}
	return false
}

// filterValues collects repeated and comma-separated values. Values
// are case-insensitive at match time; the original spelling is echoed
// in data.filters for client diagnostics.
func filterValues(q url.Values, keys ...string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, k := range keys {
		for _, raw := range q[k] {
			for _, part := range strings.Split(raw, ",") {
				part = strings.TrimSpace(part)
				if part == "" {
					continue
				}
				key := strings.ToLower(part)
				if !seen[key] {
					seen[key] = true
					out = append(out, part)
				}
			}
		}
	}
	return out
}

func matchAnyFold(value string, wanted []string) bool {
	if len(wanted) == 0 {
		return true
	}
	for _, w := range wanted {
		if strings.EqualFold(value, w) {
			return true
		}
	}
	return false
}

func normLocation(s string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(s)), "\\", "/")
}

// locationMatches is a contains-filter rather than a path equality
// filter: UI clients filter pools by a user-visible fragment ("ssd",
// "pool-a") as often as by a canonical absolute path.
func locationMatches(dir, wanted string) bool {
	if wanted == "" {
		return true
	}
	return strings.Contains(normLocation(dir), normLocation(wanted))
}
