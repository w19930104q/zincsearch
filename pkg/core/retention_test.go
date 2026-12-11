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

package core

import (
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/zincsearch/zincsearch/pkg/meta"
)

func retentionDoc(id string, ts time.Time) (string, map[string]interface{}) {
	return id, map[string]interface{}{
		"@timestamp": ts.UTC().Format(time.RFC3339),
		"message":    "log line " + id,
	}
}

func searchAllIDs(t *testing.T, index *Index, size int) map[string]bool {
	t.Helper()
	res, err := index.Search(&meta.ZincQuery{
		Query: &meta.Query{MatchAll: &meta.MatchAllQuery{}},
		Size:  size,
	})
	assert.NoError(t, err)
	ids := make(map[string]bool, len(res.Hits.Hits))
	for _, hit := range res.Hits.Hits {
		ids[hit.ID] = true
	}
	return ids
}

func TestIndex_ApplyRetention_MaxAge(t *testing.T) {
	indexName := "TestIndex_ApplyRetention_MaxAge.index_1"
	index, err := NewIndex(indexName, "", 2)
	assert.NoError(t, err)
	assert.NoError(t, StoreIndex(index))

	now := time.Now()
	for i := 0; i < 10; i++ {
		id, doc := retentionDoc("old-"+strconv.Itoa(i), now.Add(-2*time.Hour))
		assert.NoError(t, index.CreateDocument(id, doc, false))
	}
	for i := 0; i < 5; i++ {
		id, doc := retentionDoc("new-"+strconv.Itoa(i), now)
		assert.NoError(t, index.CreateDocument(id, doc, false))
	}
	waitForDocs(t, index, 15)

	assert.NoError(t, index.SetSettings(&meta.IndexSettings{
		Retention: &meta.RetentionPolicy{MaxAge: "1h"},
	}))

	deleted, err := index.ApplyRetention()
	assert.NoError(t, err)
	assert.Equal(t, uint64(10), deleted)

	ids := searchAllIDs(t, index, 100)
	assert.Len(t, ids, 5)
	for i := 0; i < 5; i++ {
		assert.True(t, ids["new-"+strconv.Itoa(i)])
	}

	// a second run deletes nothing
	deleted, err = index.ApplyRetention()
	assert.NoError(t, err)
	assert.Equal(t, uint64(0), deleted)

	assert.NoError(t, DeleteIndex(indexName))
}

func TestIndex_ApplyRetention_MaxDocs(t *testing.T) {
	indexName := "TestIndex_ApplyRetention_MaxDocs.index_1"
	index, err := NewIndex(indexName, "", 2)
	assert.NoError(t, err)
	assert.NoError(t, StoreIndex(index))

	base := time.Now().Add(-time.Hour)
	total := 100
	for i := 0; i < total; i++ {
		id, doc := retentionDoc(fmt.Sprintf("doc-%03d", i), base.Add(time.Duration(i)*time.Second))
		assert.NoError(t, index.CreateDocument(id, doc, false))
	}
	waitForDocs(t, index, total)

	assert.NoError(t, index.SetSettings(&meta.IndexSettings{
		Retention: &meta.RetentionPolicy{MaxDocs: 10},
	}))

	deleted, err := index.ApplyRetention()
	assert.NoError(t, err)
	assert.Equal(t, uint64(90), deleted)

	ids := searchAllIDs(t, index, 100)
	assert.Len(t, ids, 10)
	// the newest 10 documents are kept
	for i := 90; i < 100; i++ {
		assert.True(t, ids[fmt.Sprintf("doc-%03d", i)], "expected doc-%03d to be kept", i)
	}

	assert.NoError(t, DeleteIndex(indexName))
}

func TestIndex_ApplyRetention_Disabled(t *testing.T) {
	indexName := "TestIndex_ApplyRetention_Disabled.index_1"
	index, err := NewIndex(indexName, "", 2)
	assert.NoError(t, err)
	assert.NoError(t, StoreIndex(index))

	// no policy at all
	deleted, err := index.ApplyRetention()
	assert.NoError(t, err)
	assert.Equal(t, uint64(0), deleted)

	// empty policy
	assert.NoError(t, index.SetSettings(&meta.IndexSettings{Retention: &meta.RetentionPolicy{}}))
	deleted, err = index.ApplyRetention()
	assert.NoError(t, err)
	assert.Equal(t, uint64(0), deleted)

	// invalid policy
	assert.NoError(t, index.SetSettings(&meta.IndexSettings{Retention: &meta.RetentionPolicy{MaxAge: "not-a-duration"}}))
	_, err = index.ApplyRetention()
	assert.Error(t, err)

	assert.NoError(t, DeleteIndex(indexName))
}

// TestIndex_ApplyRetention_Perf deletes 10000 expired documents and asserts
// the cleanup finishes well within one minute, while concurrent searches and
// writes keep working.
func TestIndex_ApplyRetention_Perf(t *testing.T) {
	indexName := "TestIndex_ApplyRetention_Perf.index_1"
	index, err := NewIndex(indexName, "", 3)
	assert.NoError(t, err)
	assert.NoError(t, StoreIndex(index))

	now := time.Now()
	total := 10000
	for i := 0; i < total; i++ {
		id, doc := retentionDoc("expired-"+strconv.Itoa(i), now.Add(-2*time.Hour))
		assert.NoError(t, index.CreateDocument(id, doc, false))
	}
	waitForDocs(t, index, total)

	assert.NoError(t, index.SetSettings(&meta.IndexSettings{
		Retention: &meta.RetentionPolicy{MaxAge: "1h"},
	}))

	// concurrent searches and writes during the cleanup
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var searchErr, writeErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			_, err := index.Search(&meta.ZincQuery{
				Query: &meta.Query{MatchAll: &meta.MatchAllQuery{}},
				Size:  1,
			})
			if err != nil {
				searchErr = err
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			id, doc := retentionDoc("live-"+strconv.Itoa(i), now)
			if err := index.CreateDocument(id, doc, false); err != nil {
				writeErr = err
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()

	start := time.Now()
	deleted, err := index.ApplyRetention()
	elapsed := time.Since(start)
	close(stop)
	wg.Wait()

	assert.NoError(t, err)
	assert.NoError(t, searchErr)
	assert.NoError(t, writeErr)
	assert.Equal(t, uint64(total), deleted)
	assert.Less(t, elapsed, time.Minute, "deleting %d documents took %s", total, elapsed)
	t.Logf("deleted %d documents in %s", deleted, elapsed)

	assert.NoError(t, DeleteIndex(indexName))
}

func TestRunRetentionCleanup(t *testing.T) {
	indexName := "TestRunRetentionCleanup.index_1"
	index, err := NewIndex(indexName, "", 2)
	assert.NoError(t, err)
	assert.NoError(t, StoreIndex(index))

	now := time.Now()
	for i := 0; i < 10; i++ {
		id, doc := retentionDoc("old-"+strconv.Itoa(i), now.Add(-48*time.Hour))
		assert.NoError(t, index.CreateDocument(id, doc, false))
	}
	waitForDocs(t, index, 10)

	assert.NoError(t, index.SetSettings(&meta.IndexSettings{
		Retention: &meta.RetentionPolicy{MaxAge: "24h"},
	}))

	RunRetentionCleanup()
	assert.Eventually(t, func() bool {
		n, err := index.countDocs()
		return err == nil && n == 0
	}, 30*time.Second, 50*time.Millisecond)

	assert.NoError(t, DeleteIndex(indexName))
}
