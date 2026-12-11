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
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"
	"github.com/vcaesar/riot"
	blugeindex "github.com/vcaesar/riot/index"

	"github.com/zincsearch/zincsearch/pkg/config"
	"github.com/zincsearch/zincsearch/pkg/meta"
)

// retentionRunning guards against overlapping cleanup runs on the same index.
var retentionRunning sync.Map

func init() {
	go retentionWorker()
}

// retentionWorker periodically applies the retention policy of every index.
func retentionWorker() {
	interval := config.Global.Retention.CheckInterval
	if interval <= 0 {
		interval = time.Minute
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for range tick.C {
		RunRetentionCleanup()
	}
}

// RunRetentionCleanup runs one retention pass over all indexes.
// Documents are deleted in small batches and each batch is committed
// atomically, so a concurrent search either sees a document completely
// or not at all, and writes are not blocked while cleanup runs.
func RunRetentionCleanup() {
	for _, index := range ZINC_INDEX_LIST.List() {
		index := index
		settings := index.GetSettings()
		if settings == nil || !settings.Retention.Enabled() {
			continue
		}
		if _, loaded := retentionRunning.LoadOrStore(index.GetName(), struct{}{}); loaded {
			continue // previous cleanup still running
		}
		go func() {
			defer retentionRunning.Delete(index.GetName())
			deleted, err := index.ApplyRetention()
			if err != nil {
				log.Error().Err(err).Str("index", index.GetName()).Msg("retention cleanup failed")
				return
			}
			if deleted > 0 {
				log.Info().Str("index", index.GetName()).Uint64("deleted", deleted).Msg("retention cleanup done")
			}
		}()
	}
}

// ApplyRetention applies the index retention policy once, returns the number
// of deleted documents.
func (index *Index) ApplyRetention() (uint64, error) {
	settings := index.GetSettings()
	if settings == nil || !settings.Retention.Enabled() {
		return 0, nil
	}
	policy := settings.Retention
	if err := policy.Validate(); err != nil {
		return 0, err
	}
	timeField := policy.GetTimeField()

	var deleted uint64
	maxAge, err := policy.MaxAgeDuration()
	if err != nil {
		return 0, err
	}
	if maxAge > 0 {
		cutoff := time.Now().Add(-maxAge)
		n, err := index.deleteExpiredDocs(timeField, cutoff)
		if err != nil {
			return deleted, err
		}
		deleted += n
	}

	if policy.MaxDocs > 0 {
		n, err := index.trimOldestDocs(timeField, policy.MaxDocs)
		if err != nil {
			return deleted, err
		}
		deleted += n
	}

	if deleted > 0 {
		// refresh docNum / storageSize stats and persist index metadata
		if err := index.UpdateMetadata(); err != nil {
			log.Error().Err(err).Str("index", index.GetName()).Msg("retention update metadata failed")
		}
	}
	return deleted, nil
}

// deleteExpiredDocs deletes all documents with timeField older than cutoff.
func (index *Index) deleteExpiredDocs(timeField string, cutoff time.Time) (uint64, error) {
	var deleted uint64
	for _, shard := range index.shards {
		n, err := shard.deleteExpiredDocs(timeField, cutoff)
		if err != nil {
			return deleted, err
		}
		deleted += n
	}
	return deleted, nil
}

func (s *IndexShard) deleteExpiredDocs(timeField string, cutoff time.Time) (uint64, error) {
	var deleted uint64
	batchSize := retentionBatchSize()
	for id := int64(0); id < s.GetShardNum(); id++ {
		// when aging on @timestamp, second shards record their time range,
		// skip the ones that cannot hold expired documents
		if timeField == meta.TimeFieldName {
			s.lock.RLock()
			secondShard := s.shards[id]
			s.lock.RUnlock()
			docTimeMin := atomic.LoadInt64(&secondShard.ref.Stats.DocTimeMin)
			if docTimeMin > 0 && docTimeMin >= cutoff.UnixNano() {
				continue
			}
		}
		for {
			n, err := s.deleteExpiredDocsFromShard(id, timeField, cutoff, batchSize)
			if err != nil {
				return deleted, err
			}
			deleted += n
			if n < uint64(batchSize) {
				break
			}
		}
	}
	return deleted, nil
}

// deleteExpiredDocsFromShard deletes up to batchSize expired documents from
// one second layer shard, returns the number of deleted documents.
func (s *IndexShard) deleteExpiredDocsFromShard(shardID int64, timeField string, cutoff time.Time, batchSize int) (uint64, error) {
	query := riot.NewDateRangeInclusiveQuery(time.Time{}, cutoff, false, false).SetField(timeField)
	request := riot.NewTopNSearch(batchSize, query)
	return s.deleteDocsFromShard(shardID, request)
}

// trimOldestDocs keeps at most maxDocs documents in the index, deleting the
// oldest ones (by timeField) first.
func (index *Index) trimOldestDocs(timeField string, maxDocs uint64) (uint64, error) {
	total, err := index.countDocs()
	if err != nil {
		return 0, err
	}
	if total <= maxDocs {
		return 0, nil
	}
	excess := total - maxDocs

	var deleted uint64
	batchSize := retentionBatchSize()
	for excess > 0 {
		n := uint64(batchSize)
		if excess < n {
			n = excess
		}
		m, err := index.deleteOldestDocsBatch(timeField, int(n))
		if err != nil {
			return deleted, err
		}
		if m == 0 {
			break // nothing left to delete
		}
		excess -= m
		deleted += m
	}
	return deleted, nil
}

// countDocs returns the live document count of the index.
func (index *Index) countDocs() (uint64, error) {
	var total uint64
	for _, shard := range index.shards {
		for id := int64(0); id < shard.GetShardNum(); id++ {
			w, err := shard.GetWriter(id)
			if err != nil {
				return 0, err
			}
			r, err := w.Reader()
			if err != nil {
				return 0, err
			}
			n, err := r.Count()
			_ = r.Close()
			if err != nil {
				return 0, err
			}
			total += n
		}
	}
	return total, nil
}

// deleteOldestDocsBatch deletes the n globally oldest documents (by timeField,
// ties broken by _id) in one round: one merged search over all shard readers,
// then one atomic batch delete per first layer shard.
func (index *Index) deleteOldestDocsBatch(timeField string, n int) (uint64, error) {
	readers, err := index.GetReaders(0, 0)
	if err != nil {
		return 0, err
	}
	request := riot.NewTopNSearch(n, riot.NewMatchAllQuery()).SortBy([]string{timeField, "_id"})
	dmi, err := riot.MultiSearch(context.Background(), request, readers...)
	if err != nil {
		for _, r := range readers {
			_ = r.Close()
		}
		return 0, err
	}

	ids := make([]string, 0, n)
	next, err := dmi.Next()
	for err == nil && next != nil {
		_ = next.VisitStoredFields(func(field string, value []byte) bool {
			if field == "_id" {
				ids = append(ids, string(value))
			}
			return true
		})
		next, err = dmi.Next()
	}
	for _, r := range readers {
		_ = r.Close()
	}
	if err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}

	// group ids by first layer shard and delete them from every second layer
	// shard of it, deleting a missing id is a no-op, the same pattern the WAL
	// consumer uses for updates
	byShard := make(map[*IndexShard][]string)
	for _, id := range ids {
		shard := index.GetShardByDocID(id)
		byShard[shard] = append(byShard[shard], id)
	}
	for shard, shardIDs := range byShard {
		if err := shard.deleteDocsByID(shardIDs); err != nil {
			return 0, err
		}
	}
	return uint64(len(ids)), nil
}

// deleteDocsByID deletes the ids from every second layer shard of the first
// layer shard in a single batch commit per shard.
func (s *IndexShard) deleteDocsByID(ids []string) error {
	writers, err := s.GetWriters()
	if err != nil {
		return err
	}
	for _, w := range writers {
		batch := blugeindex.NewBatch()
		for _, id := range ids {
			batch.Delete(riot.Identifier(id))
		}
		if err := w.Batch(batch); err != nil {
			return err
		}
	}
	return nil
}

// deleteDocsFromShard finds documents with the request and deletes them in a
// single batch commit. The batch commit is atomic for new readers, readers
// already open keep their consistent snapshot.
func (s *IndexShard) deleteDocsFromShard(shardID int64, request *riot.TopNSearch) (uint64, error) {
	w, err := s.GetWriter(shardID)
	if err != nil {
		return 0, err
	}
	r, err := w.Reader()
	if err != nil {
		return 0, err
	}
	defer r.Close()
	dmi, err := r.Search(context.Background(), request)
	if err != nil {
		return 0, err
	}

	ids := make([]string, 0, request.Size())
	next, err := dmi.Next()
	for err == nil && next != nil {
		_ = next.VisitStoredFields(func(field string, value []byte) bool {
			if field == "_id" {
				ids = append(ids, string(value))
			}
			return true
		})
		next, err = dmi.Next()
	}
	if err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}

	batch := blugeindex.NewBatch()
	for _, id := range ids {
		batch.Delete(riot.Identifier(id))
	}
	if err := w.Batch(batch); err != nil {
		return 0, err
	}
	return uint64(len(ids)), nil
}

func retentionBatchSize() int {
	if config.Global.Retention.BatchSize > 0 {
		return config.Global.Retention.BatchSize
	}
	return 1024
}
