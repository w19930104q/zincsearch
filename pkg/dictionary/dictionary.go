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

// Package dictionary implements immutable whole-package synonym and ignore
// dictionaries plus lock-free snapshot publication.
package dictionary

import (
	"regexp"
	"strings"
	"sync/atomic"

	"github.com/vcaesar/riot/analysis"

	"github.com/zincsearch/zincsearch/pkg/meta"
)

// Snapshot is an immutable, fully validated dictionary version. Query paths
// retain one snapshot for the lifetime of a request, so a package replacement
// never changes the rules used by an in-flight query.
type Snapshot struct {
	config     *meta.DictionaryConfig
	components [][]string
	expansions map[string][]string
	ignored    map[string]struct{}
	revision   int64
}

// Store publishes dictionary snapshots atomically. Readers never observe a
// partially updated package and never receive a nil snapshot after construction.
type Store struct {
	current   atomic.Pointer[Snapshot]
	revisions atomic.Int64
}

// NewStore creates a store with an optional initial package. A nil package is
// represented by a non-nil empty snapshot.
func NewStore(initial *meta.DictionaryConfig) (*Store, error) {
	store := &Store{}
	snapshot, err := NewSnapshot(initial)
	if err != nil {
		return nil, err
	}
	store.current.Store(snapshot)
	return store, nil
}

// Snapshot returns the current complete dictionary version.
func (s *Store) Snapshot() *Snapshot {
	if s == nil {
		return EmptySnapshot()
	}
	return s.current.Load()
}

// Replace validates and builds a complete new package before atomically
// publishing it. Invalid packages leave the previous snapshot untouched.
func (s *Store) Replace(config *meta.DictionaryConfig) (*Snapshot, error) {
	snapshot, err := NewSnapshot(config)
	if err != nil {
		return nil, err
	}
	snapshot.revision = s.revisions.Add(1)
	s.current.Store(snapshot)
	return snapshot, nil
}

// Publish installs a snapshot already built and validated by the caller.
func (s *Store) Publish(snapshot *Snapshot) {
	if snapshot != nil {
		s.current.Store(snapshot)
	}
}

// NewSnapshot builds an immutable lookup structure from a dictionary package.
// Overlapping synonym groups are connected transitively, so a word in one group
// can expand to words in another group that shares an equivalent term.
func NewSnapshot(config *meta.DictionaryConfig) (*Snapshot, error) {
	snapshot := &Snapshot{
		config:     &meta.DictionaryConfig{},
		components: make([][]string, 0),
		expansions: make(map[string][]string),
		ignored:    make(map[string]struct{}),
	}
	if config == nil {
		return snapshot, nil
	}

	// Clone before normalization: published snapshots must not alias a config
	// owned by an HTTP request, test, or another update caller.
	normalized, err := config.Clone().Normalize()
	if err != nil {
		return nil, err
	}
	snapshot.config = normalized

	parent := make(map[string]string)
	var find func(string) string
	find = func(word string) string {
		if parent[word] != word {
			parent[word] = find(parent[word])
		}
		return parent[word]
	}
	addWord := func(word string) string {
		key := meta.NormalizeDictionaryWord(word)
		if _, ok := parent[key]; !ok {
			parent[key] = key
		}
		return key
	}
	union := func(left, right string) {
		leftRoot := find(left)
		rightRoot := find(right)
		if leftRoot != rightRoot {
			parent[rightRoot] = leftRoot
		}
	}

	for _, group := range normalized.Synonyms {
		keys := make([]string, 0, len(group.Words))
		for _, word := range group.Words {
			keys = append(keys, addWord(word))
		}
		for i := 1; i < len(keys); i++ {
			union(keys[0], keys[i])
		}
	}

	memberKeys := make(map[string][]string)
	displayTerms := make(map[string][]string)
	seenDisplay := make(map[string]map[string]struct{})
	for _, group := range normalized.Synonyms {
		for _, word := range group.Words {
			key := meta.NormalizeDictionaryWord(word)
			root := find(key)
			memberKeys[root] = append(memberKeys[root], key)
			if seenDisplay[root] == nil {
				seenDisplay[root] = make(map[string]struct{})
			}
			displayKey := meta.NormalizeDictionaryWord(word)
			if _, ok := seenDisplay[root][displayKey]; ok {
				continue
			}
			seenDisplay[root][displayKey] = struct{}{}
			displayTerms[root] = append(displayTerms[root], word)
		}
	}
	for root, keys := range memberKeys {
		terms := append([]string(nil), displayTerms[root]...)
		snapshot.components = append(snapshot.components, terms)
		for _, key := range keys {
			snapshot.expansions[key] = append([]string(nil), terms...)
		}
	}

	for _, word := range normalized.IgnoreWords {
		snapshot.ignored[meta.NormalizeDictionaryWord(word)] = struct{}{}
	}

	return snapshot, nil
}

// EmptySnapshot returns the shared empty dictionary version.
func EmptySnapshot() *Snapshot {
	return &Snapshot{
		config:     &meta.DictionaryConfig{},
		expansions: map[string][]string{},
		ignored:    map[string]struct{}{},
	}
}

// Config returns the normalized package represented by this snapshot.
func (s *Snapshot) Config() *meta.DictionaryConfig {
	if s == nil || s.config == nil {
		return &meta.DictionaryConfig{}
	}
	return s.config
}

// Revision returns the store-local replacement revision.
func (s *Snapshot) Revision() int64 {
	if s == nil {
		return 0
	}
	return s.revision
}

// HasRules reports whether the snapshot contains at least one dictionary rule.
func (s *Snapshot) HasRules() bool {
	return s != nil && (len(s.config.Synonyms) > 0 || len(s.config.IgnoreWords) > 0)
}

// IsIgnored reports whether a normalized query token is in the ignore set.
func (s *Snapshot) IsIgnored(token string) bool {
	if s == nil {
		return false
	}
	_, ok := s.ignored[meta.NormalizeDictionaryWord(token)]
	return ok
}

// Expansions returns all display terms in the equivalence component for token.
// The original token is included by the token filter, so callers normally skip
// the expansion whose normalized key equals the input token.
func (s *Snapshot) Expansions(token string) []string {
	if s == nil {
		return nil
	}
	return s.expansions[meta.NormalizeDictionaryWord(token)]
}

// TokenFilter creates the query-time filter bound to this immutable snapshot.
func (s *Snapshot) TokenFilter() analysis.TokenFilter {
	return &TokenFilter{snapshot: s}
}

// ApplyToAnalyzer copies analyzer, wraps its tokenizer with whole-package
// query-text rewriting, and appends the token-level dictionary filter. The
// original analyzer and its slices are not mutated.
func ApplyToAnalyzer(analyzer *analysis.Analyzer, snapshot *Snapshot) *analysis.Analyzer {
	if analyzer == nil || snapshot == nil || !snapshot.HasRules() {
		return analyzer
	}
	copied := *analyzer
	if analyzer.Tokenizer != nil {
		copied.Tokenizer = &queryTextTokenizer{base: analyzer.Tokenizer, snapshot: snapshot}
	}
	filters := make([]analysis.TokenFilter, 0, len(analyzer.TokenFilters)+1)
	filters = append(filters, analyzer.TokenFilters...)
	filters = append(filters, snapshot.TokenFilter())
	copied.TokenFilters = filters
	return &copied
}

// RewriteQueryText applies the complete snapshot to raw query text. Ignored
// terms are removed before analysis. Every equivalence component that occurs
// in the query contributes its remaining display terms, allowing tokenizers
// that split CJK text into characters to still receive the equivalent words.
func (s *Snapshot) RewriteQueryText(input string) string {
	if s == nil || !s.HasRules() || strings.TrimSpace(input) == "" {
		return input
	}

	rewritten := input
	for _, word := range s.config.IgnoreWords {
		rewritten = removeDictionaryTerm(rewritten, word)
	}

	additions := make([]string, 0)
	seenAddition := make(map[string]struct{})
	lowerRewritten := strings.ToLower(rewritten)
	for _, component := range s.components {
		matched := false
		for _, term := range component {
			if strings.Contains(lowerRewritten, meta.NormalizeDictionaryWord(term)) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		for _, term := range component {
			key := meta.NormalizeDictionaryWord(term)
			if strings.Contains(lowerRewritten, key) {
				continue
			}
			if _, ok := seenAddition[key]; ok {
				continue
			}
			seenAddition[key] = struct{}{}
			additions = append(additions, term)
		}
	}

	if len(additions) == 0 {
		return rewritten
	}
	return strings.TrimRight(rewritten, " \t\r\n") + " " + strings.Join(additions, " ")
}

func removeDictionaryTerm(text, term string) string {
	term = strings.TrimSpace(term)
	if term == "" {
		return text
	}
	if isASCIIWord(term) {
		pattern := `(?i)(?<![A-Za-z0-9])` + regexp.QuoteMeta(term) + `(?![A-Za-z0-9])`
		if re, err := regexp.Compile(pattern); err == nil {
			return re.ReplaceAllString(text, " ")
		}
	}
	return strings.ReplaceAll(text, term, " ")
}

func isASCIIWord(word string) bool {
	for _, r := range word {
		if r > 127 {
			return false
		}
	}
	return true
}

type queryTextTokenizer struct {
	base     analysis.Tokenizer
	snapshot *Snapshot
}

func (t *queryTextTokenizer) Tokenize(input []byte) analysis.TokenStream {
	rewritten := t.snapshot.RewriteQueryText(string(input))
	return t.base.Tokenize([]byte(rewritten))
}

// TokenFilter removes ignored query tokens and emits equivalent terms at the
// same token position. It is intended for query analysis only; indexing keeps
// its existing analyzer behavior.
type TokenFilter struct {
	snapshot *Snapshot
}

// Filter implements analysis.TokenFilter.
func (f *TokenFilter) Filter(input analysis.TokenStream) analysis.TokenStream {
	snapshot := f.snapshot
	if snapshot == nil || !snapshot.HasRules() {
		return input
	}

	output := make(analysis.TokenStream, 0, len(input)*2)
	skippedPositionIncr := 0
	for _, token := range input {
		if token == nil {
			continue
		}
		key := meta.NormalizeDictionaryWord(string(token.Term))
		if snapshot.IsIgnored(key) {
			skippedPositionIncr += token.PositionIncr
			continue
		}

		// Preserve phrase positions after removed tokens.
		token.PositionIncr += skippedPositionIncr
		skippedPositionIncr = 0
		output = append(output, token)

		for _, equivalent := range snapshot.Expansions(key) {
			if meta.NormalizeDictionaryWord(equivalent) == key {
				continue
			}
			alternative := *token
			alternative.Term = []byte(equivalent)
			alternative.PositionIncr = 0
			output = append(output, &alternative)
		}
	}
	return output
}
