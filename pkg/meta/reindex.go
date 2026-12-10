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

// Reindex job lifecycle states.
const (
	// ReindexStateRunning means the destination index is being filled and
	// incoming writes are mirrored to both indexes.
	ReindexStateRunning = "running"
	// ReindexStateSwitched means the logical name points at the destination
	// and the source index only remains until it is physically deleted.
	ReindexStateSwitched = "switched"
	// ReindexStateFailed means the migration stopped before the switch and
	// can be retried or aborted safely.
	ReindexStateFailed = "failed"
)

// ReindexJob describes one online (zero-downtime) migration of an index to
// a new index that carries updated mappings.
type ReindexJob struct {
	ID          string    `json:"id"`
	SourceIndex string    `json:"source_index"`
	TargetIndex string    `json:"target_index"`
	State       string    `json:"state"`
	// Mappings is the full mapping set applied to the destination index.
	Mappings    *Mappings `json:"mappings,omitempty"`
	CopiedDocs  int64     `json:"copied_docs"`
	TotalDocs   int64     `json:"total_docs"`
	Error       string    `json:"error,omitempty"`
	CreatedAt   int64     `json:"created_at"`
	UpdatedAt   int64     `json:"updated_at"`
}

// ReindexRequest is the body of POST /api/:target/_reindex.
// "mappings" follows the same shape as the put-mapping API; when it is
// omitted the caller may pass the mapping document directly.
type ReindexRequest struct {
	Mappings   map[string]interface{} `json:"mappings,omitempty"`
	Properties map[string]interface{} `json:"properties,omitempty"`
	// TargetIndex allows pinning the physical destination name; normally it
	// is generated as <source>.reindex.<timestamp>.
	TargetIndex string `json:"target_index,omitempty"`
}

// ReindexResponse is returned while a migration is in progress or finished.
type ReindexResponse struct {
	Message     string `json:"message"`
	ID          string `json:"id"`
	SourceIndex string `json:"source_index"`
	TargetIndex string `json:"target_index"`
	State       string `json:"state"`
	CopiedDocs  int64  `json:"copied_docs"`
	TotalDocs   int64  `json:"total_docs"`
	Error       string `json:"error,omitempty"`
}
