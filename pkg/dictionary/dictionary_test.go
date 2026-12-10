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

package dictionary

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vcaesar/riot/analysis"
	"github.com/vcaesar/riot/analysis/token"
	"github.com/vcaesar/riot/analysis/tokenizer"

	"github.com/zincsearch/zincsearch/pkg/meta"
)

func testConfig() *meta.DictionaryConfig {
	return &meta.DictionaryConfig{
		Synonyms: []meta.SynonymGroup{
			{Words: []string{"手机", "电话"}},
			{Words: []string{"电话", "移动电话"}},
		},
		IgnoreWords: []string{"促销", " 优惠 "},
	}
}

func TestNewSnapshotConnectsOverlappingGroups(t *testing.T) {
	snapshot, err := NewSnapshot(testConfig())
	require.NoError(t, err)

	assert.ElementsMatch(t, []string{"手机", "电话", "移动电话"}, snapshot.Expansions("手机"))
	assert.ElementsMatch(t, []string{"手机", "电话", "移动电话"}, snapshot.Expansions("电话"))
	assert.True(t, snapshot.IsIgnored("促销"))
	assert.True(t, snapshot.IsIgnored("优惠"))
	assert.False(t, snapshot.IsIgnored("手机"))
}

func TestTokenFilterExpandsEquivalentsAndRemovesIgnoreWords(t *testing.T) {
	snapshot, err := NewSnapshot(testConfig())
	require.NoError(t, err)

	input := analysis.TokenStream{
		{Term: []byte("手机"), PositionIncr: 1},
		{Term: []byte("促销"), PositionIncr: 1},
		{Term: []byte("电话"), PositionIncr: 1},
	}
	tokens := snapshot.TokenFilter().Filter(input)
	terms := make([]string, 0, len(tokens))
	position := 0
	positions := make([]int, 0, len(tokens))
	for _, tok := range tokens {
		terms = append(terms, string(tok.Term))
		position += tok.PositionIncr
		positions = append(positions, position)
	}

	assert.Contains(t, terms, "手机")
	assert.Contains(t, terms, "电话")
	assert.Contains(t, terms, "移动电话")
	assert.NotContains(t, terms, "促销")
	// The ignored middle token advances the original 电话 token to position 2;
	// synonym alternatives remain at the same position as their source token.
	assert.Equal(t, []int{1, 1, 1, 3, 3, 3}, positions)
}

func TestRewriteQueryTextExpandsWholeChineseWordsAndRemovesIgnoreWords(t *testing.T) {
	snapshot, err := NewSnapshot(testConfig())
	require.NoError(t, err)

	rewritten := snapshot.RewriteQueryText("手机 促销")
	assert.Contains(t, rewritten, "手机")
	assert.Contains(t, rewritten, "电话")
	assert.Contains(t, rewritten, "移动电话")
	assert.NotContains(t, rewritten, "促销")

	// The wrapped default Unicode analyzer splits Han characters, but the
	// rewritten raw text still supplies the complete equivalent words.
	analyzer := ApplyToAnalyzer(
		&analysis.Analyzer{Tokenizer: tokenizer.NewUnicodeTokenizer(), TokenFilters: []analysis.TokenFilter{token.NewLowerCaseFilter()}},
		snapshot,
	)
	tokens := analyzer.Analyze([]byte("手机 促销"))
	terms := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		terms = append(terms, string(tok.Term))
	}
	assert.Contains(t, terms, "电")
	assert.Contains(t, terms, "话")
	assert.Contains(t, terms, "移")
	assert.NotContains(t, terms, "促")
	assert.NotContains(t, terms, "销")
}

func TestStoreReplacePublishesCompleteSnapshotsAndRejectsInvalidPackage(t *testing.T) {
	store, err := NewStore(testConfig())
	require.NoError(t, err)
	oldSnapshot := store.Snapshot()
	require.NotNil(t, oldSnapshot)

	next := &meta.DictionaryConfig{
		Synonyms:    []meta.SynonymGroup{{Words: []string{"手机", "智能手机"}}},
		IgnoreWords: []string{"广告"},
	}
	nextSnapshot, err := store.Replace(next)
	require.NoError(t, err)
	assert.Equal(t, int64(1), nextSnapshot.Revision())
	assert.Same(t, nextSnapshot, store.Snapshot())
	assert.ElementsMatch(t, []string{"手机", "智能手机"}, store.Snapshot().Expansions("手机"))

	invalid := &meta.DictionaryConfig{
		Synonyms:    []meta.SynonymGroup{{Words: []string{"手机", "电话"}}},
		IgnoreWords: []string{"手机"},
	}
	_, err = store.Replace(invalid)
	require.Error(t, err)
	assert.Same(t, nextSnapshot, store.Snapshot())
	assert.False(t, store.Snapshot().IsIgnored("广告") == false && store.Snapshot().IsIgnored("手机"))
}

func TestStoreConcurrentReplaceAndReadNeverReturnsNilOrPartialRules(t *testing.T) {
	store, err := NewStore(&meta.DictionaryConfig{
		Synonyms: []meta.SynonymGroup{{Words: []string{"手机", "电话"}}},
	})
	require.NoError(t, err)

	packages := []*meta.DictionaryConfig{
		{Synonyms: []meta.SynonymGroup{{Words: []string{"手机", "电话"}}}, IgnoreWords: []string{"促销"}},
		{Synonyms: []meta.SynonymGroup{{Words: []string{"手机", "电话", "移动电话"}}}, IgnoreWords: []string{"优惠"}},
		{Synonyms: []meta.SynonymGroup{{Words: []string{"手机", "智能手机", "电话"}}}},
	}

	var wg sync.WaitGroup
	for writer := 0; writer < 8; writer++ {
		wg.Add(1)
		go func(writer int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				cfg := packages[(writer+i)%len(packages)]
				snapshot, replaceErr := store.Replace(cfg)
				assert.NoError(t, replaceErr)
				require.NotNil(t, snapshot)

				current := store.Snapshot()
				require.NotNil(t, current)
				assert.True(t, current.HasRules())
				assert.NotEmpty(t, current.Expansions("手机"))

				filtered := current.TokenFilter().Filter(analysis.TokenStream{
					{Term: []byte("手机"), PositionIncr: 1},
				})
				assert.NotEmpty(t, filtered)
			}
		}(writer)
	}

	for reader := 0; reader < 8; reader++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				snapshot := store.Snapshot()
				require.NotNil(t, snapshot)
				tokens := snapshot.TokenFilter().Filter(analysis.TokenStream{
					{Term: []byte("手机"), PositionIncr: 1},
					{Term: []byte("促销"), PositionIncr: 1},
				})
				assert.NotEmpty(t, tokens)
			}
		}()
	}

	wg.Wait()
}

func TestParseDictionaryConfigAliases(t *testing.T) {
	tests := []struct {
		name    string
		raw     any
		want    *meta.DictionaryConfig
		wantErr bool
	}{
		{
			name: "canonical",
			raw: map[string]any{
				"synonyms":     []any{map[string]any{"words": []any{"手机", "电话"}}},
				"ignore_words": []any{"促销"},
			},
			want: &meta.DictionaryConfig{
				Synonyms:    []meta.SynonymGroup{{Words: []string{"手机", "电话"}}},
				IgnoreWords: []string{"促销"},
			},
		},
		{
			name: "es style aliases and comma strings",
			raw: map[string]any{
				"dictionaries": map[string]any{
					"synonym":   []any{"手机,电话；移动电话"},
					"stopwords": []any{"的", "了"},
				},
			},
			want: &meta.DictionaryConfig{
				Synonyms:    []meta.SynonymGroup{{Words: []string{"手机", "电话", "移动电话"}}},
				IgnoreWords: []string{"的", "了"},
			},
		},
		{
			name: "equivalence map",
			raw: map[string]any{
				"equivalents": map[string]any{"手机": "电话"},
				"ignore":      "促销,广告",
			},
			want: &meta.DictionaryConfig{
				Synonyms:    []meta.SynonymGroup{{Words: []string{"手机", "电话"}}},
				IgnoreWords: []string{"促销", "广告"},
			},
		},
		{
			name: "overlap invalid",
			raw: map[string]any{
				"synonyms":     []any{[]any{"手机", "电话"}},
				"ignore_words": []any{"电话"},
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := meta.ParseDictionaryConfig(tt.raw)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}
