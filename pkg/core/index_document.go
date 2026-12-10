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
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/zincsearch/zincsearch/pkg/errors"
	"github.com/zincsearch/zincsearch/pkg/meta"
	"github.com/zincsearch/zincsearch/pkg/zutils/json"
)

// CreateDocument inserts or updates a document in the zinc index
func (index *Index) CreateDocument(docID string, doc map[string]interface{}, update bool) error {
	// metrics
	IncrMetricStatsByIndex(index.GetName(), "wal_request")

	// check WAL
	shard := index.GetShardByDocID(docID)
	if err := shard.OpenWAL(); err != nil {
		return err
	}

	secondShardID := ShardIDNeedLatest
	if update {
		secondShardID = ShardIDNeedUpdate
	}
	data, err := shard.CheckDocument(docID, doc, update, secondShardID)
	if err != nil {
		return err
	}

	if err := shard.WriteWAL(data); err != nil {
		return err
	}

	// mirror the accepted write onto an online reindex target, if any
	index.forwardReindexWrite(doc, func(target *Index, freshDoc map[string]interface{}) error {
		return target.CreateDocument(docID, freshDoc, update)
	})
	return nil
}

// GetDocument get a document in the zinc index
func (index *Index) GetDocument(docID string) (*meta.Hit, error) {
	// check WAL
	shard := index.GetShardByDocID(docID)
	if err := shard.OpenWAL(); err != nil {
		return nil, err
	}

	return shard.FindDocumentByDocID(docID)
}

// UpdateDocument updates a document in the zinc index
func (index *Index) UpdateDocument(docID string, doc map[string]interface{}, insert bool) error {
	// metrics
	IncrMetricStatsByIndex(index.GetName(), "wal_request")

	// check WAL
	shard := index.GetShardByDocID(docID)
	if err := shard.OpenWAL(); err != nil {
		return err
	}

	update := true
	secondShardID, err := shard.FindShardByDocID(docID)
	if err != nil {
		if insert && err == errors.ErrorIDNotFound {
			update = false
		} else {
			return err
		}
	}

	data, err := shard.CheckDocument(docID, doc, update, secondShardID)
	if err != nil {
		return err
	}

	if err := shard.WriteWAL(data); err != nil {
		return err
	}

	index.forwardReindexWrite(doc, func(target *Index, freshDoc map[string]interface{}) error {
		return target.UpdateDocument(docID, freshDoc, insert)
	})
	return nil
}

// DeleteDocument deletes a document in the zinc index
func (index *Index) DeleteDocument(docID string) error {
	// metrics
	IncrMetricStatsByIndex(index.GetName(), "wal_request")

	// check WAL
	shard := index.GetShardByDocID(docID)
	if err := shard.OpenWAL(); err != nil {
		return err
	}

	secondShardID, err := shard.FindShardByDocID(docID)
	if err != nil {
		return err
	}

	data := map[string]interface{}{
		meta.IDFieldName:     docID,
		meta.ActionFieldName: meta.ActionTypeDelete,
		meta.ShardFieldName:  secondShardID,
	}
	jstr, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if err := shard.WriteWAL(jstr); err != nil {
		return err
	}

	index.forwardReindexWrite(nil, func(target *Index, _ map[string]interface{}) error {
		return target.DeleteDocument(docID)
	})
	return nil
}

// forwardReindexWrite mirrors a write accepted by the source index onto the
// destination index of an in-flight online reindex. The source write is
// already durable in its WAL at this point. A forwarding failure is logged
// rather than failing the client request (the source write succeeded), and
// the pre-cutover document-count verification guarantees a switch never
// happens while the target is behind; a failed migration can then be retried
// or aborted safely.
func (index *Index) forwardReindexWrite(doc map[string]interface{}, apply func(target *Index, freshDoc map[string]interface{}) error) {
	sourceName := index.GetPhysicalName()
	targetName, ok := ZINC_REINDEX_LIST.DualWriteTarget(sourceName)
	if !ok {
		return
	}
	// the target is a hidden physical index, so look it up directly instead
	// of going through logical-name resolution
	ZINC_INDEX_LIST.lock.RLock()
	target, exists := ZINC_INDEX_LIST.Indexes[targetName]
	ZINC_INDEX_LIST.lock.RUnlock()
	if !exists {
		log.Error().
			Str("source", sourceName).
			Str("target", targetName).
			Msg("reindex target index missing, write not mirrored")
		return
	}

	// The source write path mutates the document map in place (for example it
	// removes @timestamp while building the WAL record). Give the target its
	// own deep copy of the original document, otherwise it would re-index a
	// partially consumed document and silently drop data.
	freshDoc, err := cloneDocument(doc)
	if err != nil {
		log.Error().
			Err(err).
			Str("source", sourceName).
			Str("target", targetName).
			Msg("reindex dual-write document copy failed")
		return
	}
	if err := apply(target, freshDoc); err != nil {
		log.Error().
			Err(err).
			Str("source", sourceName).
			Str("target", targetName).
			Msg("reindex dual-write failed")
	}
}

// cloneDocument returns a deep copy of a document so the reindex target can
// mutate its own copy without affecting the source write path.
func cloneDocument(doc map[string]interface{}) (map[string]interface{}, error) {
	if doc == nil {
		return nil, nil
	}
	data, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	clone := make(map[string]interface{})
	if err := json.Unmarshal(data, &clone); err != nil {
		return nil, err
	}
	return clone, nil
}

// isDateProperty returns true if the given value matches the default date format.
func isDateProperty(value string) (string, bool) {
	layout := detectTimeLayout(value)
	if layout == "" {
		return "", false
	}
	_, err := time.Parse(layout, value)
	return layout, err == nil
}

// detectTimeLayout tries to figure out the correct layout of the input date.
func detectTimeLayout(value string) string {
	layout := ""
	switch {
	case len(value) == 19 && strings.Index(value, " ") == 10:
		layout = "2006-01-02 15:04:05"
	case len(value) == 19 && strings.Index(value, "T") == 10:
		layout = "2006-01-02T15:04:05"
	case len(value) == 25 && strings.Index(value, "T") == 10:
		layout = time.RFC3339
	case len(value) == 29 && strings.Index(value, "T") == 10 && strings.Index(value, ".") == 19:
		layout = "2006-01-02T15:04:05.999Z07:00"
	}

	return layout
}
