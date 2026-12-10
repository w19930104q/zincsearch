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
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/vcaesar/riot"
	blugeindex "github.com/vcaesar/riot/index"

	"github.com/zincsearch/zincsearch/pkg/config"
	"github.com/zincsearch/zincsearch/pkg/meta"
	zincanalysis "github.com/zincsearch/zincsearch/pkg/uquery/analysis"
	"github.com/zincsearch/zincsearch/pkg/zutils/json"
)

const backupFormatVersion = 1

var restoreOperationLock sync.Mutex

type backupHeader struct {
	FormatVersion int               `json:"format_version"`
	Kind          string            `json:"kind"`
	Index         backupIndexHeader `json:"index"`
	CreatedAt     string            `json:"created_at"`
}

type backupIndexHeader struct {
	Name        string              `json:"name"`
	ShardNum    int64               `json:"shard_num"`
	StorageType string              `json:"storage_type"`
	Settings    *meta.IndexSettings `json:"settings,omitempty"`
	Mappings    *meta.Mappings      `json:"mappings,omitempty"`
}

type backupDocument struct {
	ID        string                 `json:"_id"`
	Timestamp int64                  `json:"_timestamp"`
	Source    map[string]interface{} `json:"_source"`
}

type RestoreResult struct {
	Index       string `json:"index"`
	RecordCount int64  `json:"record_count"`
}

// FlushWAL applies WAL entries that are already durable. It does not wait for
// concurrent writes, so those writes remain available while the flush runs.
func (index *Index) FlushWAL() error {
	for _, shard := range index.shards {
		if err := shard.OpenWAL(); err != nil {
			return err
		}
		shard.lock.RLock()
		walLog := shard.wal
		shard.lock.RUnlock()
		if walLog == nil {
			return errors.New("index [" + index.GetName() + "] is closed")
		}
		if err := walLog.Sync(); err != nil {
			return err
		}
		for {
			updated := shard.ConsumeWAL()
			if !updated {
				break
			}
		}
	}
	return index.UpdateMetadata()
}

func (index *Index) backupReaders() ([]*riot.Reader, error) {
	readers := make([]*riot.Reader, 0)
	for _, shard := range index.shards {
		writers, err := shard.GetWriters()
		if err != nil {
			for _, reader := range readers {
				_ = reader.Close()
			}
			return nil, err
		}
		for _, writer := range writers {
			reader, err := writer.Reader()
			if err != nil {
				for _, opened := range readers {
					_ = opened.Close()
				}
				return nil, err
			}
			readers = append(readers, reader)
		}
	}
	return readers, nil
}

// Backup writes a point-in-time NDJSON backup. Each reader is a snapshot, and
// writes committed after the readers open are intentionally left out.
func (index *Index) Backup(w io.Writer) (int64, error) {
	if err := index.FlushWAL(); err != nil {
		return 0, err
	}

	metadata := index.GetIndex()
	if metadata.Mappings == nil {
		return 0, errors.New("index [" + index.GetName() + "] has no mappings")
	}
	settings, err := cloneIndexSettings(metadata.Settings)
	if err != nil {
		return 0, err
	}
	header := backupHeader{
		FormatVersion: backupFormatVersion,
		Kind:          "zincsearch-index-backup",
		CreatedAt:     time.Now().UTC().Format(time.RFC3339Nano),
		Index: backupIndexHeader{
			Name:        metadata.Name,
			ShardNum:    metadata.ShardNum,
			StorageType: metadata.StorageType,
			Settings:    settings,
			Mappings:    metadata.Mappings.DeepClone(),
		},
	}

	readers, err := index.backupReaders()
	if err != nil {
		return 0, err
	}
	defer func() {
		for _, reader := range readers {
			_ = reader.Close()
		}
	}()

	bufferedWriter := bufio.NewWriterSize(w, config.Global.MaxDocumentSize)
	headerData, err := json.Marshal(header)
	if err != nil {
		return 0, err
	}
	if _, err = bufferedWriter.Write(append(headerData, '\n')); err != nil {
		return 0, err
	}

	ctx := context.Background()
	var count int64
	for _, reader := range readers {
		request := riot.NewAllMatches(riot.NewMatchAllQuery())
		iterator, err := reader.Search(ctx, request)
		if err != nil {
			return count, err
		}

		for {
			match, err := iterator.Next()
			if err != nil {
				return count, err
			}
			if match == nil {
				break
			}

			document := backupDocument{
				Source: make(map[string]interface{}),
			}
			var timestamp time.Time
			err = match.VisitStoredFields(func(field string, value []byte) bool {
				switch field {
				case "_id":
					document.ID = string(value)
				case "@timestamp":
					timestamp, err = riot.DecodeDateTime(value)
					if err != nil {
						return false
					}
					document.Timestamp = timestamp.UnixNano()
				case "_source":
					err = json.Unmarshal(value, &document.Source)
					return err == nil
				}
				return true
			})
			if err != nil {
				return count, err
			}
			documentData, err := json.Marshal(document)
			if err != nil {
				return count, err
			}
			if _, err = bufferedWriter.Write(append(documentData, '\n')); err != nil {
				return count, err
			}
			count++
		}
	}

	return count, bufferedWriter.Flush()
}

// RestoreBackup creates or replaces an index from an NDJSON backup and writes
// the restored documents directly to the search index. A completed restore is
// therefore searchable without waiting for the WAL consumer.
func RestoreBackup(r io.Reader, targetName string, replace bool) (result *RestoreResult, err error) {
	restoreOperationLock.Lock()
	defer restoreOperationLock.Unlock()

	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, config.Global.MaxDocumentSize), config.Global.MaxDocumentSize)
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return nil, err
		}
		return nil, errors.New("backup file is empty")
	}

	var header backupHeader
	if err := json.Unmarshal(scanner.Bytes(), &header); err != nil {
		return nil, fmt.Errorf("invalid backup header: %w", err)
	}
	if header.FormatVersion != backupFormatVersion || header.Kind != "zincsearch-index-backup" {
		return nil, errors.New("unsupported backup file format")
	}
	if targetName != "" {
		header.Index.Name = targetName
	}
	if err := CheckIndexName(header.Index.Name); err != nil {
		return nil, err
	}

	createdIndex := false
	defer func() {
		if err != nil && createdIndex && !replace {
			_ = DeleteIndex(header.Index.Name)
		}
	}()

	if _, exists := GetIndex(header.Index.Name); exists {
		if !replace {
			return nil, errors.New("index [" + header.Index.Name + "] already exists")
		}
		if err := DeleteIndex(header.Index.Name); err != nil {
			return nil, err
		}
	}

	index, err := NewIndex(header.Index.Name, header.Index.StorageType, header.Index.ShardNum)
	if err != nil {
		return nil, err
	}
	if header.Index.Settings != nil {
		analyzers, analyzerErr := zincanalysis.RequestAnalyzer(header.Index.Settings.Analysis)
		if analyzerErr != nil {
			return nil, analyzerErr
		}
		if err = index.SetSettings(header.Index.Settings); err != nil {
			return nil, err
		}
		if err = index.SetAnalyzers(analyzers); err != nil {
			return nil, err
		}
	}
	if header.Index.Mappings != nil {
		if err = index.SetMappings(header.Index.Mappings.DeepClone()); err != nil {
			return nil, err
		}
	}
	if index.GetMappings() == nil {
		if err = index.SetMappings(meta.NewMappings()); err != nil {
			return nil, err
		}
	}
	if err = StoreIndex(index); err != nil {
		return nil, err
	}
	createdIndex = true

	result = &RestoreResult{Index: header.Index.Name}
	batches := make(map[string]*blugeindex.Batch)
	batchSizes := make(map[string]int)
	for scanner.Scan() {
		if len(scanner.Bytes()) == 0 {
			continue
		}
		var document backupDocument
		if err = json.Unmarshal(scanner.Bytes(), &document); err != nil {
			return result, fmt.Errorf("invalid backup document: %w", err)
		}
		if document.ID == "" {
			return result, errors.New("backup document is missing _id")
		}

		shard := index.GetShardByDocID(document.ID)
		batch, ok := batches[shard.GetID()]
		if !ok {
			batch = blugeindex.NewBatch()
			batches[shard.GetID()] = batch
		}

		source, err := cloneBackupSource(document.Source)
		if err != nil {
			return result, err
		}
		if document.Timestamp > 0 {
			source[meta.TimeFieldName] = float64(document.Timestamp)
		}
		bdoc, err := shard.BuildBlugeDocumentFromJSON(document.ID, source)
		if err != nil {
			return result, err
		}
		batch.Insert(bdoc)
		result.RecordCount++
		batchSizes[shard.GetID()]++

		if batchSizes[shard.GetID()] >= config.Global.BatchSize {
			writer, writerErr := shard.GetWriter()
			if writerErr != nil {
				return result, writerErr
			}
			if writerErr = writer.Batch(batch); writerErr != nil {
				return result, writerErr
			}
			batch.Reset()
			batchSizes[shard.GetID()] = 0
		}
	}
	if err = scanner.Err(); err != nil {
		return result, err
	}

	for shardID, batch := range batches {
		if batchSizes[shardID] == 0 {
			continue
		}
		shard := index.shards[shardID]
		writer, err := shard.GetWriter()
		if err != nil {
			return result, err
		}
		if err = writer.Batch(batch); err != nil {
			return result, err
		}
	}

	for _, shard := range index.shards {
		index.UpdateMetadataByShard(shard.GetID())
	}
	return result, index.UpdateMetadata()
}

func cloneIndexSettings(settings *meta.IndexSettings) (*meta.IndexSettings, error) {
	if settings == nil {
		return nil, nil
	}
	data, err := json.Marshal(settings)
	if err != nil {
		return nil, err
	}
	var cloned meta.IndexSettings
	if err = json.Unmarshal(data, &cloned); err != nil {
		return nil, err
	}
	return &cloned, nil
}

func cloneBackupSource(source map[string]interface{}) (map[string]interface{}, error) {
	data, err := json.Marshal(source)
	if err != nil {
		return nil, err
	}
	var cloned map[string]interface{}
	if err = json.Unmarshal(data, &cloned); err != nil {
		return nil, err
	}
	if cloned == nil {
		cloned = make(map[string]interface{})
	}
	return cloned, nil
}
