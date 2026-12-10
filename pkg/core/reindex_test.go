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
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/zincsearch/zincsearch/pkg/meta"
)

func reindexTestMappings(typ string) *meta.Mappings {
	m := meta.NewMappings()
	prop := meta.NewProperty(typ)
	prop.Index = true
	m.SetProperty("content", prop)
	return m
}

func waitForSearchable(t *testing.T, index *Index, want int64) {
	t.Helper()
	require.Eventually(t, func() bool {
		n, err := countDocuments(index)
		return err == nil && n == want
	}, 10*time.Second, 20*time.Millisecond, "index %s did not reach %d documents", index.GetName(), want)
}

// cleanupReindexTest removes any registry entries and physical indexes left
// by a test, so repeated runs start from a clean state.
func cleanupReindexTest(t *testing.T, names ...string) {
	t.Helper()
	var targets []string
	for _, job := range ZINC_REINDEX_LIST.Jobs() {
		targets = append(targets, job.TargetIndex, job.SourceIndex)
		_ = ZINC_REINDEX_LIST.Remove(job.ID)
	}
	for _, name := range names {
		if idx, ok := GetIndex(name); ok {
			_ = DeleteIndex(idx.GetName())
		}
	}
	for _, physical := range targets {
		ZINC_INDEX_LIST.lock.RLock()
		_, ok := ZINC_INDEX_LIST.Indexes[physical]
		ZINC_INDEX_LIST.lock.RUnlock()
		if ok {
			_ = DeleteIndex(physical)
		}
	}
}

func TestReindex_MigratesDataAndSwitchesAtomically(t *testing.T) {
	sourceName := "TestReindex_Switches.source"
	cleanupReindexTest(t, sourceName)
	index, _, err := GetOrCreateIndex(sourceName, "disk", 1)
	require.NoError(t, err)

	// keyword mapping first
	require.NoError(t, index.SetMappings(reindexTestMappings("keyword")))
	require.NoError(t, StoreIndex(index))

	for i := 0; i < 20; i++ {
		require.NoError(t, index.CreateDocument(fmt.Sprintf("doc-%d", i),
			map[string]interface{}{"content": fmt.Sprintf("hello world %d", i)}, true))
	}
	waitForSearchable(t, index, 20)

	// change the field type without any downtime: keyword -> text
	job, err := StartReindex(sourceName, reindexTestMappings("text"), "")
	require.NoError(t, err)
	assert.Equal(t, meta.ReindexStateSwitched, job.State)
	assert.Equal(t, int64(20), job.TotalDocs)

	// the logical name now resolves to the new physical index
	switched, exists := GetIndex(sourceName)
	require.True(t, exists)
	assert.Equal(t, sourceName, switched.GetName())
	assert.Equal(t, "text", func() string {
		p, _ := switched.GetMappings().GetProperty("content")
		return p.Type
	}())

	waitForSearchable(t, switched, 20)

	// the target physical index now serves the logical name and is not
	// exposed as a separate entry in the index list
	ZINC_INDEX_LIST.lock.RLock()
	targetPhysical, hiddenExists := ZINC_INDEX_LIST.Indexes[job.TargetIndex]
	ZINC_INDEX_LIST.lock.RUnlock()
	require.True(t, hiddenExists)
	assert.Equal(t, sourceName, targetPhysical.GetName())
	for _, listed := range ZINC_INDEX_LIST.List() {
		// every listed index exposes a logical name, never the hidden
		// reindex physical name
		assert.NotEqual(t, job.TargetIndex, listed.GetName())
	}

	// job metadata is cleaned up after a successful switch
	_, jobExists := ZINC_REINDEX_LIST.Job(job.ID)
	assert.False(t, jobExists)
	// routing now points the logical name at the target physical index
	assert.Equal(t, job.TargetIndex, ZINC_REINDEX_LIST.Resolve(sourceName))

	require.NoError(t, DeleteIndex(switched.GetName()))
}

func TestReindex_ConcurrentWritesAreNotLost(t *testing.T) {
	sourceName := "TestReindex_ConcurrentWrites.source"
	cleanupReindexTest(t, sourceName)
	index, _, err := GetOrCreateIndex(sourceName, "disk", 1)
	require.NoError(t, err)
	require.NoError(t, index.SetMappings(reindexTestMappings("keyword")))
	require.NoError(t, StoreIndex(index))

	for i := 0; i < 10; i++ {
		require.NoError(t, index.CreateDocument(fmt.Sprintf("before-%d", i),
			map[string]interface{}{"content": "before"}, true))
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
	defer wg.Done()
		for i := 0; i < 50; i++ {
			_ = index.CreateDocument(fmt.Sprintf("during-%d", i),
				map[string]interface{}{"content": fmt.Sprintf("during %d", i)}, true)
			time.Sleep(time.Millisecond)
		}
	}()

	// give the writer a head start so dual-write is exercised
	time.Sleep(15 * time.Millisecond)
	job, err := StartReindex(sourceName, reindexTestMappings("text"), "")
	wg.Wait()
	require.NoError(t, err)

	switched, exists := GetIndex(sourceName)
	require.True(t, exists)
	// 10 pre-existing + 50 written during the migration
	waitForSearchable(t, switched, 60)

	// writes after the switch land on the new index directly
	require.NoError(t, switched.CreateDocument("after-1",
		map[string]interface{}{"content": "after switch"}, true))
	waitForSearchable(t, switched, 61)

	assert.Equal(t, int64(60), job.TotalDocs)
	require.NoError(t, DeleteIndex(switched.GetName()))
}

func TestReindex_FailedJobAutoRetriesByReusingTarget(t *testing.T) {
	sourceName := "TestReindex_AutoRetry.source"
	cleanupReindexTest(t, sourceName)
	index, _, err := GetOrCreateIndex(sourceName, "disk", 1)
	require.NoError(t, err)
	require.NoError(t, index.SetMappings(reindexTestMappings("keyword")))
	require.NoError(t, StoreIndex(index))
	require.NoError(t, index.CreateDocument("d1", map[string]interface{}{"content": "x"}, true))
	waitForSearchable(t, index, 1)

	targetName := ".reindex.TestReindex_AutoRetry.failed"
	target, err := NewIndex(targetName, "disk", 1)
	require.NoError(t, err)
	require.NoError(t, target.SetMappings(reindexTestMappings("text")))
	require.NoError(t, StoreIndex(target))

	failedJob := &meta.ReindexJob{
		ID:          "reindex-auto-retry-test",
		SourceIndex: sourceName,
		TargetIndex: targetName,
		State:       meta.ReindexStateRunning,
		Mappings:    reindexTestMappings("text"),
		CreatedAt:   time.Now().UnixNano(),
		UpdatedAt:   time.Now().UnixNano(),
	}
	require.NoError(t, ZINC_REINDEX_LIST.Register(failedJob))
	require.NoError(t, ZINC_REINDEX_LIST.MarkFailed(failedJob, fmt.Errorf("simulated failure")))

	// a write after the failure is still mirrored onto the retained target
	require.NoError(t, index.CreateDocument("d2", map[string]interface{}{"content": "y"}, true))

	// calling StartReindex again transparently retries using the same target
	job, err := StartReindex(sourceName, reindexTestMappings("text"), "")
	require.NoError(t, err)
	assert.Equal(t, meta.ReindexStateSwitched, job.State)
	assert.Equal(t, targetName, job.TargetIndex)

	switched, exists := GetIndex(sourceName)
	require.True(t, exists)
	waitForSearchable(t, switched, 2)

	require.NoError(t, DeleteIndex(switched.GetName()))
}

func TestReindex_FailedJobCanBeAbortedAndRetried(t *testing.T) {
	sourceName := "TestReindex_Retry.source"
	cleanupReindexTest(t, sourceName)
	index, _, err := GetOrCreateIndex(sourceName, "disk", 1)
	require.NoError(t, err)
	require.NoError(t, index.SetMappings(reindexTestMappings("keyword")))
	require.NoError(t, StoreIndex(index))
	require.NoError(t, index.CreateDocument("d1", map[string]interface{}{"content": "x"}, true))
	waitForSearchable(t, index, 1)

	// simulate a failed job: target exists, dual-write on, state failed
	targetName := ".reindex.TestReindex_Retry.failed"
	target, err := NewIndex(targetName, "disk", 1)
	require.NoError(t, err)
	require.NoError(t, target.SetMappings(reindexTestMappings("text")))
	require.NoError(t, StoreIndex(target))

	failedJob := &meta.ReindexJob{
		ID:          "reindex-failed-test",
		SourceIndex: sourceName,
		TargetIndex: targetName,
		State:       meta.ReindexStateRunning,
		Mappings:    reindexTestMappings("text"),
		CreatedAt:   time.Now().UnixNano(),
		UpdatedAt:   time.Now().UnixNano(),
	}
	require.NoError(t, ZINC_REINDEX_LIST.Register(failedJob))
	require.NoError(t, ZINC_REINDEX_LIST.MarkFailed(failedJob, fmt.Errorf("simulated failure")))

	// the source still fully serves reads and writes after the failure
	stillThere, exists := GetIndex(sourceName)
	require.True(t, exists)
	waitForSearchable(t, stillThere, 1)

	// abort removes the target but keeps the source intact
	require.NoError(t, AbortReindex(failedJob.ID))
	_, targetExists := GetIndex(targetName)
	assert.False(t, targetExists)
	_, sourceStillExists := GetIndex(sourceName)
	assert.True(t, sourceStillExists)

	// a fresh migration can now run successfully
	job, err := StartReindex(sourceName, reindexTestMappings("text"), "")
	require.NoError(t, err)
	assert.Equal(t, meta.ReindexStateSwitched, job.State)

	switched, exists := GetIndex(sourceName)
	require.True(t, exists)
	waitForSearchable(t, switched, 1)
	require.NoError(t, DeleteIndex(switched.GetName()))
}

func TestReindex_RejectsDuplicateRunningJob(t *testing.T) {
	sourceName := "TestReindex_Duplicate.source"
	cleanupReindexTest(t, sourceName)
	index, _, err := GetOrCreateIndex(sourceName, "disk", 1)
	require.NoError(t, err)
	require.NoError(t, index.SetMappings(reindexTestMappings("keyword")))
	require.NoError(t, StoreIndex(index))

	targetName := ".reindex.TestReindex_Duplicate.running"
	target, err := NewIndex(targetName, "disk", 1)
	require.NoError(t, err)
	require.NoError(t, StoreIndex(target))

	job := &meta.ReindexJob{
		ID:          "reindex-dup-test",
		SourceIndex: sourceName,
		TargetIndex: targetName,
		State:       meta.ReindexStateRunning,
		Mappings:    reindexTestMappings("text"),
	}
	require.NoError(t, ZINC_REINDEX_LIST.Register(job))

	_, err = StartReindex(sourceName, reindexTestMappings("text"), "")
	require.Error(t, err)

	require.NoError(t, AbortReindex(job.ID))
	require.NoError(t, DeleteIndex(sourceName))
}

func TestReindex_RoutingSurvivesRegistryReload(t *testing.T) {
	sourceName := "TestReindex_Reload.source"
	cleanupReindexTest(t, sourceName)
	index, _, err := GetOrCreateIndex(sourceName, "disk", 1)
	require.NoError(t, err)
	require.NoError(t, index.SetMappings(reindexTestMappings("keyword")))
	require.NoError(t, StoreIndex(index))
	require.NoError(t, index.CreateDocument("d1", map[string]interface{}{"content": "x"}, true))
	waitForSearchable(t, index, 1)

	job, err := StartReindex(sourceName, reindexTestMappings("text"), "")
	require.NoError(t, err)
	assert.Equal(t, meta.ReindexStateSwitched, job.State)

	switched, exists := GetIndex(sourceName)
	require.True(t, exists)
	assert.Equal(t, sourceName, switched.GetName())
	assert.Equal(t, job.TargetIndex, switched.GetPhysicalName())
	waitForSearchable(t, switched, 1)

	// emulate a process restart: rebuild the registry from persistent state
	require.NoError(t, ZINC_REINDEX_LIST.Load())
	assert.Equal(t, job.TargetIndex, ZINC_REINDEX_LIST.Resolve(sourceName))

	// the logical name still resolves and serves the migrated documents
	reloaded, exists := GetIndex(sourceName)
	require.True(t, exists)
	assert.Equal(t, job.TargetIndex, reloaded.GetPhysicalName())
	waitForSearchable(t, reloaded, 1)

	require.NoError(t, DeleteIndex(switched.GetName()))
}

func TestReindex_DualWriteRestoredAfterRegistryReload(t *testing.T) {
	sourceName := "TestReindex_Restore.source"
	cleanupReindexTest(t, sourceName)
	index, _, err := GetOrCreateIndex(sourceName, "disk", 1)
	require.NoError(t, err)
	require.NoError(t, index.SetMappings(reindexTestMappings("keyword")))
	require.NoError(t, StoreIndex(index))

	targetName := ".reindex.TestReindex_Restore.target"
	target, err := NewIndex(targetName, "disk", 1)
	require.NoError(t, err)
	require.NoError(t, target.SetMappings(reindexTestMappings("text")))
	require.NoError(t, StoreIndex(target))

	job := &meta.ReindexJob{
		ID:          "reindex-restore-test",
		SourceIndex: sourceName,
		TargetIndex: targetName,
		State:       meta.ReindexStateRunning,
		Mappings:    reindexTestMappings("text"),
		CreatedAt:   time.Now().UnixNano(),
		UpdatedAt:   time.Now().UnixNano(),
	}
	require.NoError(t, ZINC_REINDEX_LIST.Register(job))

	// emulate a process restart: rebuild the registry from persistent metadata
	require.NoError(t, ZINC_REINDEX_LIST.Load())

	mirrored, ok := ZINC_REINDEX_LIST.DualWriteTarget(sourceName)
	require.True(t, ok)
	assert.Equal(t, targetName, mirrored)

	// a write after the "restart" is still mirrored to the target
	require.NoError(t, index.CreateDocument("restart-1",
		map[string]interface{}{"content": "after reload"}, true))
	waitForSearchable(t, target, 1)

	require.NoError(t, AbortReindex(job.ID))
	require.NoError(t, DeleteIndex(sourceName))
}

func TestReindex_MergeMappingsPreservesUnchangedFields(t *testing.T) {
	sourceMappings := meta.NewMappings()
	title := meta.NewProperty("keyword")
	title.Index = true
	year := meta.NewProperty("numeric")
	year.Index = true
	sourceMappings.SetProperty("title", title)
	sourceMappings.SetProperty("year", year)

	requested := meta.NewMappings()
	newTitle := meta.NewProperty("text")
	newTitle.Index = true
	requested.SetProperty("title", newTitle)

	merged := mergeMappings(sourceMappings, requested)

	gotTitle, ok := merged.GetProperty("title")
	require.True(t, ok)
	assert.Equal(t, "text", gotTitle.Type)

	gotYear, ok := merged.GetProperty("year")
	require.True(t, ok)
	assert.Equal(t, "numeric", gotYear.Type)

	// the source mapping is not mutated by the merge
	original, _ := sourceMappings.GetProperty("title")
	assert.Equal(t, "keyword", original.Type)
}
