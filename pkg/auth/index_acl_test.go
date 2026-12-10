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
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestMatchGlob(t *testing.T) {
	tests := []struct {
		name    string
		index   string
		pattern string
		want    bool
	}{
		{name: "exact match", index: "team-a-logs", pattern: "team-a-logs", want: true},
		{name: "exact mismatch", index: "team-a-logs", pattern: "team-b-logs", want: false},
		{name: "star all", index: "anything", pattern: "*", want: true},
		{name: "prefix wildcard", index: "team-a-logs-2026", pattern: "team-a-*", want: true},
		{name: "prefix wildcard mismatch", index: "team-b-logs", pattern: "team-a-*", want: false},
		{name: "suffix wildcard", index: "prod-team-a", pattern: "*-team-a", want: true},
		{name: "middle wildcard", index: "team-a-logs", pattern: "team-*-logs", want: true},
		{name: "question mark", index: "team1", pattern: "team?", want: true},
		{name: "question mark mismatch length", index: "team12", pattern: "team?", want: false},
		{name: "empty star segment", index: "teamlogs", pattern: "team*logs", want: true},
		{name: "multiple stars", index: "a-x-y-b", pattern: "a*b", want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, matchGlob(tt.index, tt.pattern))
		})
	}
}

func TestAllowIndex(t *testing.T) {
	ZINC_CACHED_INDEX_PATTERNS.Set("team-a", []string{"team-a-*", "shared-*"})

	tests := []struct {
		name      string
		role      string
		indexName string
		want      bool
	}{
		{name: "admin always allowed", role: "admin", indexName: "team-b-secret", want: true},
		{name: "admin role id case insensitive", role: "ADMIN", indexName: "anything", want: true},
		{name: "role matches own prefix", role: "team-a", indexName: "team-a-logs", want: true},
		{name: "role matches second pattern", role: "team-a", indexName: "shared-metrics", want: true},
		{name: "role denied other team", role: "team-a", indexName: "team-b-logs", want: false},
		{name: "unknown role denied", role: "ghost", indexName: "team-a-logs", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, AllowIndex(tt.role, tt.indexName))
		})
	}
}

func TestAllowIndexEmptyPatternsDenyAll(t *testing.T) {
	ZINC_CACHED_INDEX_PATTERNS.Set("norole", []string{})
	assert.False(t, AllowIndex("norole", "any-index"))
	assert.False(t, AllowIndex("", "any-index"))
}

func TestAllowIndexPattern(t *testing.T) {
	ZINC_CACHED_INDEX_PATTERNS.Set("team-a", []string{"team-a-*"})
	allNames := []string{"team-a-1", "team-a-2", "team-b-1", "shared-1"}

	assert.True(t, AllowIndexPattern("admin", "team-b-*", allNames))
	// literal targets keep the direct allow/deny semantics
	assert.True(t, AllowIndexPattern("team-a", "team-a-1", allNames))
	assert.False(t, AllowIndexPattern("team-a", "team-b-1", allNames))
	// a wildcard fully contained inside the role's scope is allowed
	assert.True(t, AllowIndexPattern("team-a", "team-a-*", allNames))
	// a wildcard that reaches any unauthorized index is rejected
	assert.False(t, AllowIndexPattern("team-a", "*", allNames))
	// a pattern matching nothing is rejected rather than silently passing
	assert.False(t, AllowIndexPattern("team-a", "team-z-*", allNames))
}

func TestFilterIndexNames(t *testing.T) {
	ZINC_CACHED_INDEX_PATTERNS.Set("team-a", []string{"team-a-*"})
	names := []string{"team-a-1", "team-b-1", "team-a-2", "shared"}

	assert.Equal(t, names, FilterIndexNames("admin", names))
	assert.Equal(t, []string{"team-a-1", "team-a-2"}, FilterIndexNames("team-a", names))
	assert.Empty(t, FilterIndexNames("unknown", names))

	allowed := AllowedNameSet("team-a", names)
	assert.Len(t, allowed, 2)
	_, ok := allowed["team-a-1"]
	assert.True(t, ok)
	_, ok = allowed["team-b-1"]
	assert.False(t, ok)
}

func TestIndexPatternCacheUpdatesImmediately(t *testing.T) {
	ZINC_CACHED_INDEX_PATTERNS.Set("dynamic", []string{"v1-*"})
	assert.True(t, AllowIndex("dynamic", "v1-data"))
	assert.False(t, AllowIndex("dynamic", "v2-data"))

	// policy change is visible on the next check without any reload step.
	ZINC_CACHED_INDEX_PATTERNS.Set("dynamic", []string{"v1-*", "v2-*"})
	assert.True(t, AllowIndex("dynamic", "v2-data"))

	ZINC_CACHED_INDEX_PATTERNS.Delete("dynamic")
	assert.False(t, AllowIndex("dynamic", "v1-data"))
}

func TestNormalizePatterns(t *testing.T) {
	assert.Equal(t,
		[]string{"a-*", "b"},
		normalizePatterns([]string{" a-* ", "", "b", "a-*"}))
}

func BenchmarkAllowIndex_10kIndexes(b *testing.B) {
	// simulate a role with a handful of team patterns and check the cost of
	// authorizing each of ten thousand concrete index names.
	patterns := []string{"team-a-*", "team-a-shared-*", "logs-team-a-*", "archive-*"}
	ZINC_CACHED_INDEX_PATTERNS.Set("bench-role", patterns)
	names := make([]string, 10000)
	for i := range names {
		names[i] = fmt.Sprintf("team-a-logs-%05d", i)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, name := range names {
			if !AllowIndex("bench-role", name) {
				b.Fatalf("expected %s to be allowed", name)
			}
		}
	}
}

// BenchmarkBaselineMapLookup_10kIndexes measures the cheapest realistic
// per-index work a request already does (a map membership test) so the ACL
// overhead can be compared against a non-authorizing baseline.
func BenchmarkBaselineMapLookup_10kIndexes(b *testing.B) {
	names := make([]string, 10000)
	baseline := make(map[string]struct{}, 10000)
	for i := range names {
		name := fmt.Sprintf("team-a-logs-%05d", i)
		names[i] = name
		baseline[name] = struct{}{}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, name := range names {
			if _, ok := baseline[name]; !ok {
				b.Fatalf("missing %s", name)
			}
		}
	}
}
