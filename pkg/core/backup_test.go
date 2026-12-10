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
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/zincsearch/zincsearch/pkg/meta"
	"github.com/zincsearch/zincsearch/pkg/zutils/json"
)

func TestIndexBackupRestore(t *testing.T) {
	sourceName := "TestBackupRestore.source"
	targetName := "TestBackupRestore.target"

	source, err := NewIndex(sourceName, "disk", 1)
	assert.NoError(t, err)
	assert.NotNil(t, source)
	assert.NoError(t, StoreIndex(source))

	prop := meta.NewProperty("keyword")
	assert.NoError(t, source.SetMappings(meta.NewMappings()))
	source.GetMappings().SetProperty("name", prop)
	assert.NoError(t, StoreIndex(source))

	documents := map[string]map[string]interface{}{
		"doc-1": {"name": "alpha", "count": float64(1), meta.TimeFieldName: float64(1700000000000)},
		"doc-2": {"name": "beta", "count": float64(2), meta.TimeFieldName: float64(1700000001000)},
	}
	for id, doc := range documents {
		assert.NoError(t, source.CreateDocument(id, doc, false))
	}

	var backup bytes.Buffer
	count, err := source.Backup(&backup)
	assert.NoError(t, err)
	assert.Equal(t, int64(2), count)

	lines := strings.Split(strings.TrimSpace(backup.String()), "\n")
	assert.Len(t, lines, 3)

	var header backupHeader
	assert.NoError(t, json.Unmarshal([]byte(lines[0]), &header))
	assert.Equal(t, backupFormatVersion, header.FormatVersion)
	assert.Equal(t, sourceName, header.Index.Name)
	assert.Contains(t, header.Index.Mappings.Properties, "name")

	result, err := RestoreBackup(bytes.NewReader(backup.Bytes()), targetName, false)
	assert.NoError(t, err)
	assert.Equal(t, targetName, result.Index)
	assert.Equal(t, int64(2), result.RecordCount)

	restored, exists := GetIndex(targetName)
	assert.True(t, exists)
	restoredMapping, ok := restored.GetMappings().GetProperty("name")
	assert.True(t, ok)
	assert.Equal(t, "keyword", restoredMapping.Type)

	hit, err := restored.GetDocument("doc-1")
	assert.NoError(t, err)
	assert.Equal(t, "alpha", hit.Source.(map[string]interface{})["name"])
	assert.Equal(t, time.UnixMilli(1700000000000).UnixNano(), hit.Timestamp.UnixNano())

	searchResponse, err := restored.Search(&meta.ZincQuery{
		Query: &meta.Query{MatchAll: &meta.MatchAllQuery{}},
	})
	assert.NoError(t, err)
	assert.Equal(t, 2, searchResponse.Hits.Total.Value)

	assert.NoError(t, DeleteIndex(sourceName))
	assert.NoError(t, DeleteIndex(targetName))
}

func TestIndexBackupKeepsConcurrentWritesAvailable(t *testing.T) {
	indexName := "TestBackupConcurrentWrites.index_1"
	index, err := NewIndex(indexName, "disk", 1)
	assert.NoError(t, err)
	assert.NoError(t, StoreIndex(index))
	assert.NoError(t, index.CreateDocument("before", map[string]interface{}{"name": "before"}, false))

	done := make(chan error, 1)
	go func() {
		done <- index.CreateDocument("during", map[string]interface{}{"name": "during"}, false)
	}()

	var backup bytes.Buffer
	_, backupErr := index.Backup(&backup)
	writeErr := <-done
	assert.NoError(t, backupErr)
	assert.NoError(t, writeErr)

	assert.Eventually(t, func() bool {
		hit, err := index.GetDocument("during")
		return err == nil && hit.Source.(map[string]interface{})["name"] == "during"
	}, 5*time.Second, 10*time.Millisecond)
	assert.NoError(t, DeleteIndex(indexName))
}

func TestRestoreBackupRejectsInvalidFile(t *testing.T) {
	_, err := RestoreBackup(strings.NewReader("not-a-backup\n"), "", false)
	assert.Error(t, err)
}

func TestRestoreBackupCleansUpFailedNewIndex(t *testing.T) {
	sourceName := "TestBackupRestoreCleanup.source"
	index, err := NewIndex(sourceName, "disk", 1)
	assert.NoError(t, err)
	assert.NoError(t, StoreIndex(index))

	var backup bytes.Buffer
	_, err = index.Backup(&backup)
	assert.NoError(t, err)

	invalidBackup := bytes.NewBuffer(append(backup.Bytes(), []byte("{not-json}\n")...))
	_, err = RestoreBackup(invalidBackup, "TestBackupRestoreCleanup.target", false)
	assert.Error(t, err)
	_, exists := GetIndex("TestBackupRestoreCleanup.target")
	assert.False(t, exists)

	assert.NoError(t, DeleteIndex(sourceName))
}
