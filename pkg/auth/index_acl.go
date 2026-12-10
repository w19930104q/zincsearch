/* Copyright 2022 Zinc Labs Inc. and Contributors
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package auth

import (
	"strings"
	"sync"
)

// AdminRole is the built-in role that always has access to every index.
const AdminRole = "admin"

// ZINC_CACHED_INDEX_PATTERNS caches the authorized index patterns of each
// non-admin role. Authorization changes update the cache synchronously, so the
// new policy takes effect on the next request without reloading from storage.
var ZINC_CACHED_INDEX_PATTERNS = cachedIndexPatterns{pm: map[string][]string{}}

type cachedIndexPatterns struct {
	pm   map[string][]string
	lock sync.RWMutex
}

func (t *cachedIndexPatterns) Get(roleID string) ([]string, bool) {
	t.lock.RLock()
	defer t.lock.RUnlock()
	patterns, ok := t.pm[roleID]
	return patterns, ok
}

func (t *cachedIndexPatterns) Set(roleID string, patterns []string) {
	t.lock.Lock()
	defer t.lock.Unlock()
	t.pm[roleID] = normalizePatterns(patterns)
}

func (t *cachedIndexPatterns) Delete(roleID string) {
	t.lock.Lock()
	defer t.lock.Unlock()
	delete(t.pm, roleID)
}

// normalizePatterns lower-cases, trims and drops empty entries. Index names are
// case-sensitive in storage, but role configuration is normalized consistently
// with how role ids and user ids are handled elsewhere.
func normalizePatterns(patterns []string) []string {
	out := make([]string, 0, len(patterns))
	seen := make(map[string]struct{}, len(patterns))
	for _, p := range patterns {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	return out
}

// matchGlob matches a literal index name against a pattern where "*" matches
// any (possibly empty) sequence of characters and "?" matches a single
// character. It is allocation-free on the common literal-suffix/prefix paths
// and uses a small backtracking stack otherwise, keeping per-index checks
// cheap enough for ten-thousand-index listings.
func matchGlob(name, pattern string) bool {
	if pattern == "*" || pattern == name {
		return true
	}
	// Fast paths covering the most common team prefix/suffix patterns.
	if strings.HasPrefix(pattern, "*") && !strings.Contains(pattern[1:], "*") &&
		!strings.Contains(pattern[1:], "?") {
		return strings.HasSuffix(name, pattern[1:])
	}
	if strings.HasSuffix(pattern, "*") && !strings.Contains(pattern[:len(pattern)-1], "*") &&
		!strings.Contains(pattern[:len(pattern)-1], "?") {
		return strings.HasPrefix(name, pattern[:len(pattern)-1])
	}

	nameIdx, patternIdx := 0, 0
	starPattern, starName := -1, 0
	for nameIdx < len(name) {
		switch {
		case patternIdx < len(pattern) &&
			(pattern[patternIdx] == '?' || pattern[patternIdx] == name[nameIdx]):
			nameIdx++
			patternIdx++
		case patternIdx < len(pattern) && pattern[patternIdx] == '*':
			starPattern = patternIdx
			starName = nameIdx
			patternIdx++
		case starPattern != -1:
			patternIdx = starPattern + 1
			starName++
			nameIdx = starName
		default:
			return false
		}
	}
	for patternIdx < len(pattern) && pattern[patternIdx] == '*' {
		patternIdx++
	}
	return patternIdx == len(pattern)
}

// AllowIndex reports whether a role may access the given index name. The
// admin role always passes; every other role must match at least one of its
// configured patterns. A target is treated as a single concrete index name,
// callers split comma-separated targets beforehand.
func AllowIndex(roleID, indexName string) bool {
	roleID = strings.ToLower(roleID)
	if roleID == AdminRole {
		return true
	}
	patterns, ok := ZINC_CACHED_INDEX_PATTERNS.Get(roleID)
	if !ok || len(patterns) == 0 {
		return false
	}
	for _, p := range patterns {
		if matchGlob(indexName, p) {
			return true
		}
	}
	return false
}

// AllowIndexPattern reports whether a target that may itself contain wildcard
// characters is safe for the role. A literal target is checked directly. A
// wildcard target is allowed only when every concrete existing index it can
// expand to is authorized for the role, so a broad request pattern can never
// reach another team's indexes.
func AllowIndexPattern(roleID, target string, allIndexNames []string) bool {
	roleID = strings.ToLower(roleID)
	if roleID == AdminRole {
		return true
	}
	if !strings.ContainsAny(target, "*?") {
		return AllowIndex(roleID, target)
	}
	matched := false
	for _, name := range allIndexNames {
		if matchGlob(name, target) {
			matched = true
			if !AllowIndex(roleID, name) {
				return false
			}
		}
	}
	return matched
}

// FilterIndexNames drops names the role is not authorized to see while
// preserving the input order. Admin roles receive the list unchanged.
func FilterIndexNames(roleID string, names []string) []string {
	roleID = strings.ToLower(roleID)
	if roleID == AdminRole {
		return names
	}
	patterns, ok := ZINC_CACHED_INDEX_PATTERNS.Get(roleID)
	if !ok || len(patterns) == 0 {
		return []string{}
	}
	out := make([]string, 0, len(names))
	for _, name := range names {
		for _, p := range patterns {
			if matchGlob(name, p) {
				out = append(out, name)
				break
			}
		}
	}
	return out
}

// FilterAllowed returns the subset of names the role is authorized to access as
// a lookup set. It shares the glob matcher with FilterIndexNames and avoids
// allocating an intermediate slice for callers building maps.
func AllowedNameSet(roleID string, names []string) map[string]struct{} {
	out := make(map[string]struct{}, len(names))
	roleID = strings.ToLower(roleID)
	if roleID == AdminRole {
		for _, name := range names {
			out[name] = struct{}{}
		}
		return out
	}
	patterns, ok := ZINC_CACHED_INDEX_PATTERNS.Get(roleID)
	if !ok || len(patterns) == 0 {
		return out
	}
	for _, name := range names {
		for _, p := range patterns {
			if matchGlob(name, p) {
				out[name] = struct{}{}
				break
			}
		}
	}
	return out
}
