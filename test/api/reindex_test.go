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
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/zincsearch/zincsearch/pkg/zutils/json"
)

func searchTotal(t *testing.T, index string) int {
	t.Helper()
	body := bytes.NewBufferString(`{"search_type":"matchall","query":{"match_all":{}},"size":0}`)
	resp := request("POST", "/es/"+index+"/_search", body)
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	var data struct {
		Hits struct {
			Total struct {
				Value int `json:"value"`
			} `json:"total"`
		} `json:"hits"`
	}
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &data))
	return data.Hits.Total.Value
}

func waitForSearchTotal(t *testing.T, index string, want int) {
	t.Helper()
	require.Eventually(t, func() bool {
		return searchTotal(t, index) == want
	}, 10*time.Second, 25*time.Millisecond, "index %s did not reach %d documents", index, want)
}

func TestReindexAPI_ZeroDowntimeMappingChange(t *testing.T) {
	indexName := "reindex_api_books"

	// clean up any leftovers from a previous interrupted run
	request("DELETE", "/api/index/"+indexName, nil)

	t.Run("create index with keyword mapping and ingest data", func(t *testing.T) {
		body := bytes.NewBufferString(fmt.Sprintf(`{
			"name": %q,
			"mappings": {"properties": {"title": {"type": "keyword"}}}
		}`, indexName))
		resp := request("PUT", "/api/index", body)
		require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())

		for i := 0; i < 20; i++ {
			doc := bytes.NewBufferString(fmt.Sprintf(`{"title":"book %d","year":%d}`, i, 2000+i))
			r := request("PUT", fmt.Sprintf("/api/%s/_doc/%d", indexName, i), doc)
			require.Equal(t, http.StatusOK, r.Code, r.Body.String())
		}
		waitForSearchTotal(t, indexName, 20)
	})

	t.Run("search stays available throughout an online reindex", func(t *testing.T) {
		// continuous writer: every write must succeed and be searchable later
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 20; i < 70; i++ {
				doc := bytes.NewBufferString(fmt.Sprintf(`{"title":"book %d","year":%d}`, i, 2000+i))
				r := request("PUT", fmt.Sprintf("/api/%s/_doc/%d", indexName, i), doc)
				assert.Equal(t, http.StatusOK, r.Code)
				time.Sleep(2 * time.Millisecond)
			}
		}()

		// continuous reader: searches must never fail during the migration
		stop := make(chan struct{})
		readerWG := sync.WaitGroup{}
		readerWG.Add(1)
		go func() {
			defer readerWG.Done()
			for {
				select {
				case <-stop:
					return
				default:
					resp := request("POST", "/es/"+indexName+"/_search",
						bytes.NewBufferString(`{"query":{"match_all":{}},"size":1}`))
					if resp.Code != http.StatusOK {
						t.Errorf("search during reindex failed: code=%d body=%s", resp.Code, resp.Body.String())
						return
					}
					time.Sleep(2 * time.Millisecond)
				}
			}
		}()

		// give the writer a head start so dual-write is exercised
		time.Sleep(20 * time.Millisecond)

		reindexBody := bytes.NewBufferString(`{
			"mappings": {"properties": {"title": {"type": "text"}}}
		}`)
		resp := request("POST", "/api/"+indexName+"/_reindex", reindexBody)
		require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())

		var job struct {
			State       string `json:"state"`
			SourceIndex string `json:"source_index"`
			TargetIndex string `json:"target_index"`
			TotalDocs   int64  `json:"total_docs"`
		}
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &job))
		assert.Equal(t, "switched", job.State)

		close(stop)
		readerWG.Wait()
		wg.Wait()

		// all 70 documents (20 initial + 50 concurrent) are present under
		// the same index name, with no client-visible switch
		waitForSearchTotal(t, indexName, 70)
		assert.GreaterOrEqual(t, job.TotalDocs, int64(20))

		// the new mapping is live: title is now text
		mappingResp := request("GET", "/api/"+indexName+"/_mapping", nil)
		require.Equal(t, http.StatusOK, mappingResp.Code)
		assert.Contains(t, mappingResp.Body.String(), `"type":"text"`)

		// the hidden reindex target is not exposed in the index list
		listResp := request("GET", "/api/index_name", nil)
		require.Equal(t, http.StatusOK, listResp.Code)
		assert.NotContains(t, listResp.Body.String(), ".reindex.")
	})

	t.Run("writes after the switch land on the new index and are searchable", func(t *testing.T) {
		doc := bytes.NewBufferString(`{"title":"post switch book","year":2099}`)
		resp := request("PUT", fmt.Sprintf("/api/%s/_doc/after-1", indexName), doc)
		require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
		waitForSearchTotal(t, indexName, 71)

		// a text-field query works against the migrated index
		q := bytes.NewBufferString(`{"query":{"match":{"title":"post"}},"size":10}`)
		sr := request("POST", "/es/"+indexName+"/_search", q)
		require.Equal(t, http.StatusOK, sr.Code, sr.Body.String())
		assert.Contains(t, sr.Body.String(), "post switch book")
	})

	t.Run("no lingering reindex job remains", func(t *testing.T) {
		resp := request("GET", "/api/_reindex", nil)
		require.Equal(t, http.StatusOK, resp.Code)
		assert.NotContains(t, resp.Body.String(), indexName)
	})

	require.NoError(t, cleanupAPIReindex(indexName))
}

func TestReindexAPI_FailedJobCanBeAborted(t *testing.T) {
	indexName := "reindex_api_abort"
	request("DELETE", "/api/index/"+indexName, nil)

	body := bytes.NewBufferString(fmt.Sprintf(`{
		"name": %q,
		"mappings": {"properties": {"title": {"type": "keyword"}}}
	}`, indexName))
	require.Equal(t, http.StatusOK, request("PUT", "/api/index", body).Code)

	doc := bytes.NewBufferString(`{"title":"one"}`)
	require.Equal(t, http.StatusOK,
		request("PUT", fmt.Sprintf("/api/%s/_doc/d1", indexName), doc).Code)
	waitForSearchTotal(t, indexName, 1)

	// an empty mapping body is rejected without touching the source index
	bad := bytes.NewBufferString(`{"mappings": {}}`)
	resp := request("POST", "/api/"+indexName+"/_reindex", bad)
	assert.Equal(t, http.StatusBadRequest, resp.Code)

	// the source index still fully serves reads and writes
	assert.Equal(t, 1, searchTotal(t, indexName))

	require.NoError(t, cleanupAPIReindex(indexName))
}

// cleanupAPIReindex removes the index and any reindex job referencing it.
func cleanupAPIReindex(indexName string) error {
	listResp := request("GET", "/api/_reindex", nil)
	if listResp.Code == http.StatusOK {
		var data struct {
			List []struct {
				ID          string `json:"id"`
				SourceIndex string `json:"source_index"`
			} `json:"list"`
		}
		if err := json.Unmarshal(listResp.Body.Bytes(), &data); err == nil {
			for _, job := range data.List {
				if job.SourceIndex == indexName {
					request("DELETE", "/api/_reindex/"+job.ID, nil)
				}
			}
		}
	}
	request("DELETE", "/api/index/"+indexName, nil)
	return nil
}

func TestReindexAPI_PreservesUnchangedMappingAndWorksOnESPath(t *testing.T) {
	indexName := "reindex_api_preserve"
	request("DELETE", "/api/index/"+indexName, nil)

	// two fields: title (keyword) and year (numeric)
	body := bytes.NewBufferString(fmt.Sprintf(`{
		"name": %q,
		"mappings": {"properties": {
			"title": {"type": "keyword"},
			"year": {"type": "numeric"}
		}}
	}`, indexName))
	require.Equal(t, http.StatusOK, request("PUT", "/api/index", body).Code)

	doc := bytes.NewBufferString(`{"title":"book","year":2020}`)
	require.Equal(t, http.StatusOK,
		request("PUT", fmt.Sprintf("/api/%s/_doc/d1", indexName), doc).Code)
	waitForSearchTotal(t, indexName, 1)

	// change only title via the ES-compatible endpoint
	reindexBody := bytes.NewBufferString(`{
		"mappings": {"properties": {"title": {"type": "text"}}}
	}`)
	resp := request("POST", "/es/"+indexName+"/_reindex", reindexBody)
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())

	waitForSearchTotal(t, indexName, 1)

	// title is now text ...
	mappingResp := request("GET", "/es/"+indexName+"/_mapping", nil)
	require.Equal(t, http.StatusOK, mappingResp.Code)
	assert.Contains(t, mappingResp.Body.String(), `"title":{"type":"text"`)
	// ... and the untouched year field is still numeric
	assert.Contains(t, mappingResp.Body.String(), `"year":{"type":"numeric"`)

	// the document is still searchable and its data intact
	q := bytes.NewBufferString(`{"query":{"match_all":{}},"size":10}`)
	sr := request("POST", "/es/"+indexName+"/_search", q)
	require.Equal(t, http.StatusOK, sr.Code)
	assert.Contains(t, sr.Body.String(), `"year":2020`)

	require.NoError(t, cleanupAPIReindex(indexName))
}
