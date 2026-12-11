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

package meta

import (
	"fmt"
	"time"
)

type Index struct {
	ShardNum    int64                  `json:"shard_num"`
	Name        string                 `json:"name"`
	StorageType string                 `json:"storage_type"`
	Settings    *IndexSettings         `json:"settings,omitempty"`
	Mappings    *Mappings              `json:"mappings,omitempty"`
	Shards      map[string]*IndexShard `json:"shards"`
	Stats       IndexStat              `json:"stats"`
	Version     string                 `json:"version"`
}

type IndexShard struct {
	ShardNum int64               `json:"shard_num"`
	ID       string              `json:"id"`
	NodeID   string              `json:"node_id"` // remote instance ID
	Shards   []*IndexSecondShard `json:"shards"`
	Stats    IndexStat           `json:"stats"`
}

type IndexSecondShard struct {
	ID    int64     `json:"id"`
	Stats IndexStat `json:"stats"`
}

type IndexStat struct {
	DocTimeMin  int64  `json:"doc_time_min"`
	DocTimeMax  int64  `json:"doc_time_max"`
	DocNum      uint64 `json:"doc_num"`
	StorageSize uint64 `json:"storage_size"`
	WALSize     uint64 `json:"wal_size"`
}

type IndexSimple struct {
	Name        string                 `json:"name"`
	StorageType string                 `json:"storage_type"`
	ShardNum    int64                  `json:"shard_num"`
	Settings    *IndexSettings         `json:"settings,omitempty"`
	Mappings    map[string]interface{} `json:"mappings,omitempty"`
}

type IndexSettings struct {
	NumberOfShards   int64            `json:"number_of_shards,omitempty"`
	NumberOfReplicas int64            `json:"number_of_replicas,omitempty"`
	Analysis         *IndexAnalysis   `json:"analysis,omitempty"`
	Retention        *RetentionPolicy `json:"retention,omitempty"`
}

// RetentionPolicy configures automatic cleanup of documents in an index.
// The cleanup runs periodically in the background and removes whole documents;
// a concurrent search either sees a document completely or not at all.
type RetentionPolicy struct {
	// TimeField is the date field used to evaluate the age of a document.
	// It defaults to @timestamp when empty.
	TimeField string `json:"time_field,omitempty"`
	// MaxAge is a duration string (e.g. "168h", "720h"). Documents with a
	// TimeField value older than now-MaxAge are deleted. Empty disables
	// time based expiry.
	MaxAge string `json:"max_age,omitempty"`
	// MaxDocs caps the number of documents kept in the index. When the index
	// grows beyond MaxDocs the oldest documents (by TimeField) are deleted
	// first. Zero disables document count based trimming.
	MaxDocs uint64 `json:"max_docs,omitempty"`
}

// Enabled returns true if the policy deletes anything.
func (p *RetentionPolicy) Enabled() bool {
	return p != nil && (p.MaxAge != "" || p.MaxDocs > 0)
}

// GetTimeField returns the configured time field or the default @timestamp.
func (p *RetentionPolicy) GetTimeField() string {
	if p.TimeField == "" {
		return TimeFieldName
	}
	return p.TimeField
}

// MaxAgeDuration parses MaxAge, returns 0 when empty.
func (p *RetentionPolicy) MaxAgeDuration() (time.Duration, error) {
	if p == nil || p.MaxAge == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(p.MaxAge)
	if err != nil {
		return 0, fmt.Errorf("retention max_age [%s] parse err: %s", p.MaxAge, err.Error())
	}
	if d <= 0 {
		return 0, fmt.Errorf("retention max_age [%s] must be positive", p.MaxAge)
	}
	return d, nil
}

// Validate checks the policy is usable.
func (p *RetentionPolicy) Validate() error {
	if p == nil {
		return nil
	}
	if _, err := p.MaxAgeDuration(); err != nil {
		return err
	}
	return nil
}

type IndexAnalysis struct {
	Analyzer    map[string]*Analyzer   `json:"analyzer,omitempty"`
	CharFilter  map[string]interface{} `json:"char_filter,omitempty"`
	Tokenizer   map[string]interface{} `json:"tokenizer,omitempty"`
	TokenFilter map[string]interface{} `json:"token_filter,omitempty"`
	Filter      map[string]interface{} `json:"filter,omitempty"` // compatibility with es, alias for TokenFilter
}
