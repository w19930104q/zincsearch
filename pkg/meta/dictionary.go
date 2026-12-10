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

package meta

import (
	"bytes"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/zincsearch/zincsearch/pkg/zutils/json"
)

// DictionaryConfig is the complete, replaceable dictionary package for one
// index. Synonym groups contain words that should match each other at query
// time. IgnoreWords are removed from query tokens before matching.
type DictionaryConfig struct {
	Synonyms    []SynonymGroup `json:"synonyms,omitempty"`
	IgnoreWords []string       `json:"ignore_words,omitempty"`
	Version     int64          `json:"version,omitempty"`
	UpdatedAt   string         `json:"updated_at,omitempty"`
}

// SynonymGroup is one equivalence group. Every word in the group expands to
// the other words in the connected group while analyzing a query.
type SynonymGroup struct {
	Words []string `json:"words"`
}

var dictionaryWordSeparators = regexp.MustCompile(`[\s,，;；|/]+`)

// NormalizeDictionaryWord returns the stable lookup key for a dictionary word.
// Display values are preserved in snapshots; lookup uses this normalized key.
func NormalizeDictionaryWord(word string) string {
	return strings.ToLower(strings.TrimSpace(word))
}

// UnmarshalJSON accepts the canonical object as well as common alias shapes
// used by operators and dictionary files. The normalized result always uses
// DictionaryConfig/SynonymGroup as its persisted representation.
func (d *DictionaryConfig) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*d = DictionaryConfig{}
		return nil
	}

	var raw any
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parsed, err := ParseDictionaryConfig(raw)
	if err != nil {
		return err
	}
	*d = *parsed
	return nil
}

var (
	dictionarySynonymKeys = []string{
		"synonyms", "synonym", "synonym_groups", "synonym_words",
		"equivalents", "equivalent_words", "equivalentWords",
		"equivalent_terms", "equivalentTerms", "equivalence",
		"equivalences", "equivalent", "word_groups", "groups", "aliases",
	}
	dictionaryIgnoreKeys = []string{
		"ignore_words", "ignoreWords", "ignored_words", "ignoredWords",
		"ignore_terms", "ignored_terms", "ignore", "ignored",
		"stop_words", "stopWords", "stopword", "stopwords",
		"stop_word", "stop",
	}
)

// ParseDictionaryConfig decodes a dictionary package from JSON-like values.
// It supports canonical groups, arrays of comma-separated words, and simple
// key/value equivalence maps.
func ParseDictionaryConfig(value any) (*DictionaryConfig, error) {
	cfg := &DictionaryConfig{}

	switch v := value.(type) {
	case nil:
		return cfg.Normalize()
	case *DictionaryConfig:
		if v == nil {
			return cfg.Normalize()
		}
		*cfg = *v
	case DictionaryConfig:
		cfg = &v
	case map[string]any:
		if nested, ok := dictionaryNestedConfig(v); ok {
			return ParseDictionaryConfig(nested)
		}
		if raw, ok := dictionaryMapValue(v, "words", "terms", "values"); ok {
			groups, err := ParseSynonymGroups(raw)
			if err != nil {
				return nil, err
			}
			cfg.Synonyms = groups
		}
		if raw, ok := dictionaryMapValue(v, dictionarySynonymKeys...); ok {
			groups, err := ParseSynonymGroups(raw)
			if err != nil {
				return nil, err
			}
			cfg.Synonyms = append(cfg.Synonyms, groups...)
		}
		if raw, ok := dictionaryMapValue(v, dictionaryIgnoreKeys...); ok {
			words, err := parseWordList(raw)
			if err != nil {
				return nil, err
			}
			cfg.IgnoreWords = append(cfg.IgnoreWords, words...)
		}
		if raw, ok := dictionaryMapValue(v, "version", "revision"); ok {
			cfg.Version = anyToInt64(raw)
		}
		if raw, ok := dictionaryMapValue(v, "updated_at", "updatedAt", "update_time"); ok {
			cfg.UpdatedAt = anyToString(raw)
		}
	case []any:
		groups, err := ParseSynonymGroups(v)
		if err != nil {
			return nil, err
		}
		cfg.Synonyms = groups
	case string:
		cfg.Synonyms = parseDictionaryText(v)
	default:
		return nil, fmt.Errorf("unsupported dictionary config type %T", value)
	}

	return cfg.Normalize()
}

// ParseSynonymGroups decodes synonym groups from arrays, objects, or text.
func ParseSynonymGroups(value any) ([]SynonymGroup, error) {
	switch v := value.(type) {
	case nil:
		return nil, nil
	case []SynonymGroup:
		return v, nil
	case []any:
		groups := make([]SynonymGroup, 0, len(v))
		for i, item := range v {
			switch itemValue := item.(type) {
			case string:
				groups = append(groups, parseDictionaryText(itemValue)...)
			case []any:
				words, err := parseWordList(itemValue)
				if err != nil {
					return nil, fmt.Errorf("synonym group %d: %w", i, err)
				}
				groups = append(groups, SynonymGroup{Words: words})
			case map[string]any:
				group, err := parseSynonymGroupMap(itemValue)
				if err != nil {
					return nil, fmt.Errorf("synonym group %d: %w", i, err)
				}
				groups = append(groups, group)
			default:
				return nil, fmt.Errorf("synonym group %d has unsupported type %T", i, item)
			}
		}
		return groups, nil
	case map[string]any:
		group, err := parseSynonymGroupMap(v)
		if err != nil {
			return nil, err
		}
		return []SynonymGroup{group}, nil
	case string:
		return parseDictionaryText(v), nil
	default:
		return nil, fmt.Errorf("unsupported synonym groups type %T", value)
	}
}

func parseSynonymGroupMap(m map[string]any) (SynonymGroup, error) {
	if raw, ok := dictionaryMapValue(m, "words", "terms", "values", "synonyms", "group"); ok {
		words, err := parseWordList(raw)
		if err != nil {
			return SynonymGroup{}, err
		}
		return SynonymGroup{Words: words}, nil
	}

	group := SynonymGroup{}
	for key, raw := range m {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		group.Words = append(group.Words, key)
		words, err := parseWordList(raw)
		if err != nil {
			return SynonymGroup{}, err
		}
		group.Words = append(group.Words, words...)
	}
	return group, nil
}

func parseDictionaryText(text string) []SynonymGroup {
	normalized := strings.NewReplacer("->", ",", "=>", ",", "→", ",").Replace(text)
	lines := strings.Split(normalized, "\n")
	groups := make([]SynonymGroup, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		words := splitDictionaryWords(line)
		if len(words) > 0 {
			groups = append(groups, SynonymGroup{Words: words})
		}
	}
	return groups
}

func parseWordList(value any) ([]string, error) {
	switch v := value.(type) {
	case nil:
		return nil, nil
	case string:
		return splitDictionaryWords(v), nil
	case []string:
		return v, nil
	case []any:
		words := make([]string, 0, len(v))
		for i, item := range v {
			if item == nil {
				continue
			}
			word, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("word %d has type %T", i, item)
			}
			words = append(words, word)
		}
		return words, nil
	default:
		return nil, fmt.Errorf("unsupported word list type %T", value)
	}
}

func splitDictionaryWords(text string) []string {
	normalized := strings.NewReplacer("->", ",", "=>", ",", "→", ",", "=", ",").Replace(text)
	parts := dictionaryWordSeparators.Split(normalized, -1)
	words := make([]string, 0, len(parts))
	for _, part := range parts {
		if word := strings.TrimSpace(part); word != "" {
			words = append(words, word)
		}
	}
	return words
}

func dictionaryNestedConfig(m map[string]any) (any, bool) {
	for _, key := range []string{"dictionary", "dictionaries", "dict", "config", "settings"} {
		if raw, ok := m[key]; ok {
			if _, isMap := raw.(map[string]any); isMap {
				return raw, true
			}
		}
	}
	return nil, false
}

func dictionaryMapValue(m map[string]any, keys ...string) (any, bool) {
	wanted := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		wanted[strings.ToLower(key)] = struct{}{}
	}
	for key, value := range m {
		if _, ok := wanted[strings.ToLower(key)]; ok {
			return value, true
		}
	}
	return nil, false
}

// UnmarshalJSON allows index settings payloads to use either the canonical
// settings.dictionary object or top-level dictionary alias fields.
func (s *IndexSettings) UnmarshalJSON(data []byte) error {
	type plainIndexSettings IndexSettings
	var decoded plainIndexSettings
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*s = IndexSettings(decoded)

	if s.Dictionary != nil {
		return nil
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if _, ok := dictionaryMapValue(raw, append(append([]string{}, dictionarySynonymKeys...), dictionaryIgnoreKeys...)...); !ok {
		return nil
	}
	config, err := ParseDictionaryConfig(raw)
	if err != nil {
		return err
	}
	s.Dictionary = config
	return nil
}

func anyToString(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case float64:
		return strconv.FormatInt(int64(v), 10)
	default:
		return ""
	}
}

func anyToInt64(value any) int64 {
	switch v := value.(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	case int:
		return int64(v)
	case string:
		n, _ := strconv.ParseInt(v, 10, 64)
		return n
	default:
		return 0
	}
}

// Clone returns a deep copy of the dictionary package. Snapshots use this so
// later normalization or caller mutation cannot change a published version.
func (d *DictionaryConfig) Clone() *DictionaryConfig {
	if d == nil {
		return nil
	}
	clone := &DictionaryConfig{
		Version:   d.Version,
		UpdatedAt: d.UpdatedAt,
	}
	if d.Synonyms != nil {
		clone.Synonyms = make([]SynonymGroup, len(d.Synonyms))
		for i, group := range d.Synonyms {
			clone.Synonyms[i] = SynonymGroup{Words: append([]string(nil), group.Words...)}
		}
	}
	if d.IgnoreWords != nil {
		clone.IgnoreWords = append([]string(nil), d.IgnoreWords...)
	}
	return clone
}

// Normalize validates and canonicalizes the package. It returns the same
// receiver for convenient use in handlers and core update paths.
func (d *DictionaryConfig) Normalize() (*DictionaryConfig, error) {
	if d == nil {
		return nil, nil
	}

	normalized := &DictionaryConfig{
		Version:   d.Version,
		UpdatedAt: d.UpdatedAt,
	}

	for _, group := range d.Synonyms {
		words := dedupeDictionaryWords(group.Words)
		if len(words) == 0 {
			continue
		}
		normalized.Synonyms = append(normalized.Synonyms, SynonymGroup{Words: words})
	}
	normalized.IgnoreWords = dedupeDictionaryWords(d.IgnoreWords)

	ignored := make(map[string]struct{}, len(normalized.IgnoreWords))
	for _, word := range normalized.IgnoreWords {
		ignored[NormalizeDictionaryWord(word)] = struct{}{}
	}
	for _, group := range normalized.Synonyms {
		for _, word := range group.Words {
			if _, ok := ignored[NormalizeDictionaryWord(word)]; ok {
				return nil, fmt.Errorf("dictionary word %q cannot be both an equivalent word and an ignored word", word)
			}
		}
	}

	*d = *normalized
	return d, nil
}

func dedupeDictionaryWords(words []string) []string {
	result := make([]string, 0, len(words))
	seen := make(map[string]struct{}, len(words))
	for _, word := range words {
		word = strings.TrimSpace(word)
		if word == "" {
			continue
		}
		key := NormalizeDictionaryWord(word)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, word)
	}
	return result
}

// NormalizeDictionary accepts both canonical and plural settings keys and
// replaces the request-local alias with the persisted canonical field.
func (s *IndexSettings) NormalizeDictionary() error {
	if s == nil {
		return nil
	}
	if s.Dictionary == nil && s.Dictionaries != nil {
		s.Dictionary = s.Dictionaries
	}
	s.Dictionaries = nil
	if s.Dictionary != nil {
		_, err := s.Dictionary.Normalize()
		return err
	}
	return nil
}
