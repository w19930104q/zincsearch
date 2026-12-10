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

package api

import (
	"bytes"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/zincsearch/zincsearch/pkg/meta"
	"github.com/zincsearch/zincsearch/pkg/zutils/json"
)

const dictionaryIndexName = "TestDictionary_Chinese.index_1"

func dictionaryMustJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	require.NoError(t, err)
	return data
}

func dictionarySearchIDs(t *testing.T, path string, query map[string]any) (int, []string, string) {
	t.Helper()
	resp := request(http.MethodPost, path, bytes.NewBuffer(dictionaryMustJSON(t, query)))
	var searchResponse meta.SearchResponse
	if err := json.Unmarshal(resp.Body.Bytes(), &searchResponse); err != nil {
		return resp.Code, nil, resp.Body.String()
	}
	ids := make([]string, 0, len(searchResponse.Hits.Hits))
	for _, hit := range searchResponse.Hits.Hits {
		ids = append(ids, hit.ID)
	}
	return resp.Code, ids, resp.Body.String()
}

func dictionaryEventuallyIDs(t *testing.T, path string, query map[string]any, wanted ...string) []string {
	t.Helper()
	var ids []string
	require.Eventually(t, func() bool {
		code, got, _ := dictionarySearchIDs(t, path, query)
		if code != http.StatusOK {
			return false
		}
		ids = got
		for _, want := range wanted {
			if !assert.ObjectsAreEqual(containsString(ids, want), true) {
				return false
			}
		}
		return true
	}, 15*time.Second, 50*time.Millisecond, "timed out waiting for dictionary search %s", path)
	return ids
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestDictionaryChineseEquivalenceAndAtomicUpdate(t *testing.T) {
	// Start from a clean fixture and always remove it after the test.
	request(http.MethodDelete, "/api/index/"+dictionaryIndexName, nil)
	t.Cleanup(func() {
		request(http.MethodDelete, "/api/index/"+dictionaryIndexName, nil)
	})

	createBody := map[string]any{
		"name":         dictionaryIndexName,
		"storage_type": "disk",
		"mappings": map[string]any{
			"properties": map[string]any{
				"title": map[string]any{"type": "text"},
			},
		},
	}
	createResp := request(http.MethodPut, "/api/index/"+dictionaryIndexName,
		bytes.NewBuffer(dictionaryMustJSON(t, createBody)))
	require.Equal(t, http.StatusOK, createResp.Code, createResp.Body.String())

	documents := map[string]map[string]any{
		"dict-phone":    {"title": "电话"},
		"dict-mobile":   {"title": "手机"},
		"dict-promo":    {"title": "促销"},
		"dict-computer": {"title": "电脑"},
	}
	for id, doc := range documents {
		docResp := request(http.MethodPut,
			fmt.Sprintf("/api/%s/_doc/%s", dictionaryIndexName, id),
			bytes.NewBuffer(dictionaryMustJSON(t, doc)))
		require.Equal(t, http.StatusOK, docResp.Code, docResp.Body.String())
		waitForDocument(t, dictionaryIndexName, id)
	}

	phoneQuery := map[string]any{
		"query": map[string]any{"match": map[string]any{"title": "手机"}},
		"size":  20,
	}

	// Before the dictionary is installed, searching 手机 finds the document
	// literally containing 手机 and not the document containing 电话.
	var beforeIDs []string
	require.Eventually(t, func() bool {
		code, ids, _ := dictionarySearchIDs(t, "/es/"+dictionaryIndexName+"/_search", phoneQuery)
		if code != http.StatusOK || !containsString(ids, "dict-mobile") {
			return false
		}
		beforeIDs = ids
		return true
	}, 15*time.Second, 50*time.Millisecond)
	assert.NotContains(t, beforeIDs, "dict-phone")

	dictionaryPackage := map[string]any{
		"synonyms": []any{
			map[string]any{"words": []any{"手机", "电话"}},
		},
		"ignore_words": []any{"促销"},
	}
	updateResp := request(http.MethodPut, "/api/"+dictionaryIndexName+"/_dictionary",
		bytes.NewBuffer(dictionaryMustJSON(t, dictionaryPackage)))
	require.Equal(t, http.StatusOK, updateResp.Code, updateResp.Body.String())
	assert.Contains(t, updateResp.Body.String(), "手机")
	assert.Contains(t, updateResp.Body.String(), "电话")

	getResp := request(http.MethodGet, "/api/"+dictionaryIndexName+"/_dictionary", nil)
	require.Equal(t, http.StatusOK, getResp.Code, getResp.Body.String())
	assert.Contains(t, getResp.Body.String(), `"ignore_words":["促销"]`)

	// The ES-compatible route automatically applies the complete package.
	afterIDs := dictionaryEventuallyIDs(t,
		"/es/"+dictionaryIndexName+"/_search", phoneQuery,
		"dict-mobile", "dict-phone",
	)
	assert.NotContains(t, afterIDs, "dict-promo")

	reverseQuery := map[string]any{
		"query": map[string]any{"match": map[string]any{"title": "电话"}},
		"size":  20,
	}
	reverseIDs := dictionaryEventuallyIDs(t,
		"/es/"+dictionaryIndexName+"/_search", reverseQuery,
		"dict-phone", "dict-mobile",
	)
	assert.NotContains(t, reverseIDs, "dict-promo")

	// The native /api V1 search route uses the same index dictionary snapshot.
	v1Query := map[string]any{
		"search_type": "match",
		"max_results": 20,
		"query": map[string]any{
			"field": "title",
			"term":  "手机",
		},
	}
	var nativeIDs []string
	require.Eventually(t, func() bool {
		code, ids, _ := dictionarySearchIDs(t, "/api/"+dictionaryIndexName+"/_search", v1Query)
		if code != http.StatusOK {
			return false
		}
		nativeIDs = ids
		return containsString(ids, "dict-phone") && containsString(ids, "dict-mobile")
	}, 15*time.Second, 50*time.Millisecond)
	assert.Contains(t, nativeIDs, "dict-phone")

	// An ignored query term is removed before matching.
	ignoredQuery := map[string]any{
		"query": map[string]any{"match": map[string]any{"title": "促销"}},
		"size":  20,
	}
	ignoredCode, ignoredIDs, ignoredBody := dictionarySearchIDs(t, "/es/"+dictionaryIndexName+"/_search", ignoredQuery)
	require.Equal(t, http.StatusOK, ignoredCode, ignoredBody)
	assert.Empty(t, ignoredIDs)

	// Concurrent whole-package replacements and searches must never expose an
	// empty/incomplete package or a failed search request.
	packages := []map[string]any{
		{
			"synonyms":     []any{map[string]any{"words": []any{"手机", "电话"}}},
			"ignore_words": []any{"促销"},
		},
		{
			"synonyms":     []any{map[string]any{"words": []any{"手机", "电话", "移动电话"}}},
			"ignore_words": []any{"促销", "广告"},
		},
	}
	var updateFailures int64
	var searchFailures int64
	var wg sync.WaitGroup
	for writer := 0; writer < 6; writer++ {
		wg.Add(1)
		go func(writer int) {
			defer wg.Done()
			for i := 0; i < 12; i++ {
				pkg := packages[(writer+i)%len(packages)]
				resp := request(http.MethodPut, "/api/"+dictionaryIndexName+"/_dictionaries",
					bytes.NewBuffer(dictionaryMustJSON(t, pkg)))
				if resp.Code != http.StatusOK {
					atomic.AddInt64(&updateFailures, 1)
				}
			}
		}(writer)
	}
	for reader := 0; reader < 8; reader++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				code, ids, _ := dictionarySearchIDs(t, "/es/"+dictionaryIndexName+"/_search", phoneQuery)
				if code != http.StatusOK || len(ids) == 0 {
					atomic.AddInt64(&searchFailures, 1)
				}
			}
		}()
	}
	wg.Wait()
	assert.Zero(t, atomic.LoadInt64(&updateFailures))
	assert.Zero(t, atomic.LoadInt64(&searchFailures))

	// A rejected whole package must not replace the current usable snapshot.
	invalidPackage := map[string]any{
		"synonyms":     []any{map[string]any{"words": []any{"手机", "电话"}}},
		"ignore_words": []any{"电话"},
	}
	invalidResp := request(http.MethodPut, "/api/"+dictionaryIndexName+"/_dictionary",
		bytes.NewBuffer(dictionaryMustJSON(t, invalidPackage)))
	assert.Equal(t, http.StatusBadRequest, invalidResp.Code)
	stillGood := dictionaryEventuallyIDs(t,
		"/es/"+dictionaryIndexName+"/_search", phoneQuery,
		"dict-phone", "dict-mobile",
	)
	assert.Contains(t, stillGood, "dict-phone")
}
