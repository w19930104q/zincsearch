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
	"errors"
	"fmt"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/zincsearch/zincsearch/pkg/config"
	"github.com/zincsearch/zincsearch/pkg/meta"
	"github.com/zincsearch/zincsearch/pkg/zutils/json"
)

const (
	// reindexBatchSize is the page size used while scanning the source index.
	reindexBatchSize = 500
	// reindexWaitWALTimeout bounds how long we wait for the background WAL
	// consumer to make pending writes visible before verification.
	reindexWaitWALTimeout = 60 * time.Second
	// reindexEmptyRetries bounds retries when the first scan page is empty
	// because WAL entries are still being consumed.
	reindexEmptyRetries = 5
)

// reindexHiddenPrefix marks physical indexes created by online reindex.
const reindexHiddenPrefix = ".reindex."

// mergeMappings produces the destination mapping. It starts from a deep copy
// of the source mapping and overlays the requested properties, so changing a
// field type only requires sending that field while all other fields survive.
func mergeMappings(sourceMappings, requested *meta.Mappings) *meta.Mappings {
	merged := meta.NewMappings()
	if sourceMappings != nil {
		merged = sourceMappings.DeepClone()
	}
	if requested == nil {
		return merged
	}
	for field, prop := range requested.ListProperty() {
		merged.SetProperty(field, prop)
	}
	return merged
}

// StartReindex runs an online, zero-downtime migration of sourceIndex onto a
// new index that carries targetMappings. It returns once the logical index
// name has been atomically switched to the new index.
//
// Guarantees:
//   - the source index stays readable and writable for the whole operation
//   - every write accepted during the migration is mirrored to the target
//   - the switch only happens after the document counts match
//   - any failure leaves the source fully serving; the job can be retried
func StartReindex(sourceName string, targetMappings *meta.Mappings, targetName string) (*meta.ReindexJob, error) {
	if targetMappings == nil || targetMappings.Len() == 0 {
		return nil, errors.New("reindex: target mappings must not be empty")
	}

	source, exists := GetIndex(sourceName)
	if !exists {
		return nil, errors.New("index " + sourceName + " does not exists")
	}

	mu := ZINC_REINDEX_LIST.JobLock(sourceName)
	mu.Lock()
	defer mu.Unlock()

	// Build the destination mapping on top of the source mapping: every field
	// the caller did not mention is preserved, while the requested fields are
	// replaced (this is what makes a field *type change* a reindex operation).
	mergedMappings := mergeMappings(source.GetMappings(), targetMappings)

	// a still-running migration must not be started twice; a failed job is
	// transparently retried by reusing its target below
	if job, ok := ZINC_REINDEX_LIST.JobForSource(sourceName); ok && job.State == meta.ReindexStateRunning {
		return nil, fmt.Errorf("reindex job %s for index %s is already %s; retry or abort it first",
			job.ID, sourceName, job.State)
	}

	job, target, err := prepareReindex(source, mergedMappings, targetName)
	if err != nil {
		return nil, err
	}

	if err := runReindex(job, source, target); err != nil {
		_ = ZINC_REINDEX_LIST.MarkFailed(job, err)
		return nil, err
	}
	return job, nil
}

// prepareReindex builds the target index and registers dual-write. It is
// idempotent: retrying a failed job reuses the persisted target index.
func prepareReindex(source *Index, targetMappings *meta.Mappings, targetName string) (*meta.ReindexJob, *Index, error) {
	now := time.Now().UnixNano()

	// reuse target from a previous failed attempt when possible
	if job, ok := ZINC_REINDEX_LIST.JobForSource(source.ref.Name); ok {
		ZINC_INDEX_LIST.lock.RLock()
		target, found := ZINC_INDEX_LIST.Indexes[job.TargetIndex]
		ZINC_INDEX_LIST.lock.RUnlock()
		if found && job.State == meta.ReindexStateFailed {
			job.State = meta.ReindexStateRunning
			job.Error = ""
			job.UpdatedAt = now
			if err := ZINC_REINDEX_LIST.Register(job); err != nil {
				return nil, nil, err
			}
			return job, target, nil
		}
	}

	if targetName == "" {
		targetName = fmt.Sprintf("%s%s%d", reindexHiddenPrefix, source.ref.Name, now)
	} else {
		if err := CheckIndexName(targetName); err != nil {
			return nil, nil, err
		}
		if _, exists := GetIndex(targetName); exists {
			return nil, nil, errors.New("index " + targetName + " already exists")
		}
	}

	// build the destination with the same shard layout and settings, but the
	// newly requested mappings
	target, err := NewIndex(targetName, source.GetStorageType(), source.GetShardNum())
	if err != nil {
		return nil, nil, err
	}
	if settings := source.GetSettings(); settings != nil {
		if err := target.SetSettings(settings); err != nil {
			return nil, nil, err
		}
	}

	job := &meta.ReindexJob{
		ID:          fmt.Sprintf("reindex-%d", now),
		SourceIndex: source.GetName(),
		TargetIndex: targetName,
		State:       meta.ReindexStateRunning,
		Mappings:    targetMappings.DeepClone(),
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	return job, target, nil
}

// runReindex performs the copy and the atomic switch.
func runReindex(job *meta.ReindexJob, source, target *Index) error {
	log.Info().
		Str("source", job.SourceIndex).
		Str("target", job.TargetIndex).
		Msg("reindex: start online migration")

	// Configure the target before dual-write is switched on. The job lock
	// held by StartReindex serialises migrations for this source, and the
	// registry registration below is the point after which every incoming
	// write is mirrored, so no write can land on the source unseen.
	if err := target.SetMappings(job.Mappings); err != nil {
		return err
	}
	if err := StoreIndex(target); err != nil {
		return err
	}

	// dual-write must be active before any document is copied, otherwise a
	// write landing between scan and switch could be lost
	if err := ZINC_REINDEX_LIST.Register(job); err != nil {
		return err
	}

	// Make every document accepted before the migration started searchable
	// first. Otherwise the first match_all page could come back empty while
	// the background WAL consumer is still indexing, and the copy loop would
	// stop having transferred nothing.
	if err := waitForWALConsumed(source); err != nil {
		return err
	}

	copied, err := copyDocuments(source, target, job)
	if err != nil {
		return err
	}
	job.CopiedDocs = copied

	// let every mirrored write become searchable on both sides before the
	// final count comparison
	if err := waitForWALConsumed(source); err != nil {
		return err
	}
	if err := waitForWALConsumed(target); err != nil {
		return err
	}

	sourceCount, err := countDocuments(source)
	if err != nil {
		return err
	}
	targetCount, err := countDocuments(target)
	if err != nil {
		return err
	}
	job.TotalDocs = sourceCount
	if err := ZINC_REINDEX_LIST.Update(job); err != nil {
		return err
	}

	if sourceCount != targetCount {
		return fmt.Errorf("reindex: document count mismatch, source=%d target=%d; job left in failed state for retry",
			sourceCount, targetCount)
	}

	// Atomic cutover: the logical name now points at the target and dual-write
	// stops. This is an in-memory map update plus a durable routing write, so
	// no in-flight read or write is interrupted and no index is closed.
	if err := ZINC_REINDEX_LIST.Switch(job); err != nil {
		return err
	}

	// The source physical index is no longer reachable through any logical
	// name. Close and remove it after the switch; a failure here only leaves
	// orphan disk space and is retried by CleanupSwitchedReindex, never an
	// outage because routing already serves every request from the target.
	if err := deletePhysicalIndex(job.SourceIndex); err != nil {
		log.Error().Err(err).Str("index", job.SourceIndex).Msg("reindex: source index cleanup failed")
	} else {
		// only drop the finished job once its source is fully cleaned up
		if err := ZINC_REINDEX_LIST.Remove(job.ID); err != nil {
			log.Error().Err(err).Str("job", job.ID).Msg("reindex: job cleanup failed")
		}
	}

	log.Info().
		Str("source", job.SourceIndex).
		Str("target", job.TargetIndex).
		Int64("docs", sourceCount).
		Msg("reindex: migration completed and switched")
	return nil
}

// copyDocuments scans the source index with match_all pagination and writes
// every document into the target using its original _id, so retries and
// overlapping dual-writes converge on the same document.
func copyDocuments(source, target *Index, job *meta.ReindexJob) (int64, error) {
	var copied int64
	from := 0
	emptyRetries := 0

	for {
		query := &meta.ZincQuery{
			Query:  map[string]interface{}{"match_all": map[string]interface{}{}},
			From:   from,
			Size:   reindexBatchSize,
			Source: true,
		}
		resp, err := source.Search(query)
		if err != nil {
			return copied, err
		}
		if len(resp.Hits.Hits) == 0 {
			// An empty page can be a transient state while the WAL consumer
			// is applying recent writes (for example at from=0). Retry a few
			// times instead of terminating the whole migration.
			if from == 0 && copied == 0 && emptyRetries < reindexEmptyRetries {
				emptyRetries++
				if err := waitForWALConsumed(source); err != nil {
					return copied, err
				}
				continue
			}
			break
		}
		emptyRetries = 0

		for _, hit := range resp.Hits.Hits {
			doc, err := hitSource(hit)
			if err != nil {
				return copied, err
			}
			// _id is always present, so the target write is an upsert
			if err := target.CreateDocument(hit.ID, doc, true); err != nil {
				return copied, err
			}
			copied++
		}

		job.CopiedDocs = copied
		_ = ZINC_REINDEX_LIST.Update(job)

		if len(resp.Hits.Hits) < reindexBatchSize {
			break
		}
		from += len(resp.Hits.Hits)
	}

	return copied, nil
}

func hitSource(hit meta.Hit) (map[string]interface{}, error) {
	if hit.Source == nil {
		return map[string]interface{}{}, nil
	}
	if doc, ok := hit.Source.(map[string]interface{}); ok {
		normalizeReindexSource(doc, hit)
		return doc, nil
	}
	data, err := json.Marshal(hit.Source)
	if err != nil {
		return nil, err
	}
	doc := make(map[string]interface{})
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	normalizeReindexSource(doc, hit)
	return doc, nil
}

// normalizeReindexSource restores the internal representation of fields that
// the search layer formats for responses. In particular @timestamp is stored
// as nanoseconds internally but returned as time.Time.
func normalizeReindexSource(doc map[string]interface{}, hit meta.Hit) {
	if _, ok := doc[meta.TimeFieldName]; ok {
		if ts, ok := doc[meta.TimeFieldName].(time.Time); ok {
			doc[meta.TimeFieldName] = ts.UnixNano()
		}
		return
	}
	if !hit.Timestamp.IsZero() {
		doc[meta.TimeFieldName] = hit.Timestamp.UnixNano()
	}
}

// countDocuments returns the number of live documents currently searchable.
func countDocuments(index *Index) (int64, error) {
	query := &meta.ZincQuery{
		Query:  map[string]interface{}{"match_all": map[string]interface{}{}},
		Size:   0,
		Source: false,
	}
	resp, err := index.Search(query)
	if err != nil {
		return 0, err
	}
	return int64(resp.Hits.Total.Value), nil
}

// waitForWALConsumed blocks until the index has no pending WAL entries, so
// all accepted writes are visible to searches.
func waitForWALConsumed(index *Index) error {
	deadline := time.Now().Add(reindexWaitWALTimeout)
	stableRounds := 0
	for {
		pending, err := index.pendingWALEntries()
		if err != nil {
			return err
		}
		if pending > 0 {
			stableRounds = 0
		} else {
			// Require two consecutive consumer intervals with zero pending
			// entries. This rules out a transient zero read in the gap
			// between a new write landing and the next WAL consumer tick.
			stableRounds++
			if stableRounds >= 2 {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("reindex: timeout waiting for WAL of index %s to drain", index.GetName())
		}
		time.Sleep(config.Global.WalSyncInterval)
	}
}

// pendingWALEntries sums unconsumed WAL records across the index shards.
func (index *Index) pendingWALEntries() (uint64, error) {
	var total uint64
	for _, shard := range index.shards {
		n, err := shard.PendingWALEntries()
		if err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

// AbortReindex cancels a failed or running migration without touching the
// source index: dual-write state is removed and the hidden target index is
// physically deleted. It provides the safe "start over" path.
func AbortReindex(jobID string) error {
	job, ok := ZINC_REINDEX_LIST.Job(jobID)
	if !ok {
		return errors.New("reindex job " + jobID + " does not exists")
	}

	mu := ZINC_REINDEX_LIST.JobLock(job.SourceIndex)
	mu.Lock()
	defer mu.Unlock()

	if job.State == meta.ReindexStateSwitched {
		// post-switch cleanup: remove the orphan source physical index and
		// the routing entry, then drop the job record
		if err := deletePhysicalIndex(job.SourceIndex); err != nil {
			return err
		}
		_ = ZINC_REINDEX_LIST.DeleteRouting(job.SourceIndex)
		return ZINC_REINDEX_LIST.Remove(jobID)
	}

	if err := ZINC_REINDEX_LIST.Remove(jobID); err != nil {
		return err
	}
	// the target is a hidden physical index; look it up directly
	ZINC_INDEX_LIST.lock.RLock()
	_, exists := ZINC_INDEX_LIST.Indexes[job.TargetIndex]
	ZINC_INDEX_LIST.lock.RUnlock()
	if exists {
		if err := DeleteIndex(job.TargetIndex); err != nil {
			return err
		}
	}
	return nil
}

// CleanupSwitchedReindex removes a finished job record after its source
// index cleanup succeeded.
func CleanupSwitchedReindex(jobID string) error {
	job, ok := ZINC_REINDEX_LIST.Job(jobID)
	if !ok {
		return nil
	}
	if job.State != meta.ReindexStateSwitched {
		return fmt.Errorf("reindex job %s is in state %s, abort it instead", jobID, job.State)
	}
	if _, exists := GetIndex(job.SourceIndex); exists {
		if err := DeleteIndex(job.SourceIndex); err != nil {
			return err
		}
	}
	return ZINC_REINDEX_LIST.Remove(jobID)
}
