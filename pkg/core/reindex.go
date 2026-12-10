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
	"sync"

	"github.com/rs/zerolog/log"

	"github.com/zincsearch/zincsearch/pkg/meta"
	"github.com/zincsearch/zincsearch/pkg/metadata"
)

// ZINC_REINDEX_LIST keeps the in-memory state of online reindex jobs.
// Every state change is persisted through metadata.Reindex first, so a
// process restart can reconstruct the exact dual-write set.
var ZINC_REINDEX_LIST = NewReindexList()

// ReindexList tracks zero-downtime migrations.
//
// Two indexes are involved in every migration:
//   - source: the index clients keep reading from and writing to
//   - target: a newly created hidden index with the requested mappings
//
// While a job is active, writes to the source are mirrored onto the target.
// After the data has been copied and verified, the target physically takes
// over the source name (directory + metadata rename), which is atomic from
// the clients' point of view.
type ReindexList struct {
	lock sync.RWMutex
	// jobs keyed by job id
	jobs map[string]*meta.ReindexJob
	// routing maps a logical index name to the physical index serving it
	routing map[string]string
	// dualWrite maps a source index name to its migration target
	dualWrite map[string]string
	// jobLocks serialise retries for the same source index
	jobLocks map[string]*sync.Mutex
}

func NewReindexList() *ReindexList {
	return &ReindexList{
		jobs:      make(map[string]*meta.ReindexJob),
		routing:   make(map[string]string),
		dualWrite: make(map[string]string),
		jobLocks:  make(map[string]*sync.Mutex),
	}
}

// Load reconstructs registry state from persistent metadata. It is called
// once at startup and is safe to call again in tests.
func (rl *ReindexList) Load() error {
	jobs, err := metadata.Reindex.List()
	if err != nil {
		return err
	}
	routing, err := metadata.Reindex.GetRouting()
	if err != nil {
		return err
	}

	rl.lock.Lock()
	defer rl.lock.Unlock()
	rl.jobs = make(map[string]*meta.ReindexJob, len(jobs))
	rl.routing = routing
	if rl.routing == nil {
		rl.routing = make(map[string]string)
	}
	rl.dualWrite = make(map[string]string)

	for _, job := range jobs {
		rl.jobs[job.ID] = job
		if job.State == meta.ReindexStateRunning {
			// dual-write survives a restart; the copy resumes on retry
			rl.dualWrite[job.SourceIndex] = job.TargetIndex
		}
	}
	return nil
}

// JobLock returns the mutex serialising operations against one source index.
func (rl *ReindexList) JobLock(source string) *sync.Mutex {
	rl.lock.Lock()
	defer rl.lock.Unlock()
	mu, ok := rl.jobLocks[source]
	if !ok {
		mu = new(sync.Mutex)
		rl.jobLocks[source] = mu
	}
	return mu
}

// Register starts tracking a running job and enables dual-write.
func (rl *ReindexList) Register(job *meta.ReindexJob) error {
	if err := metadata.Reindex.Set(job); err != nil {
		return err
	}
	rl.lock.Lock()
	rl.jobs[job.ID] = job
	rl.dualWrite[job.SourceIndex] = job.TargetIndex
	rl.lock.Unlock()
	return nil
}

// Update persists progress/state changes of an existing job.
func (rl *ReindexList) Update(job *meta.ReindexJob) error {
	if err := metadata.Reindex.Set(job); err != nil {
		return err
	}
	rl.lock.Lock()
	rl.jobs[job.ID] = job
	// a switched job no longer mirrors writes
	switch job.State {
	case meta.ReindexStateSwitched:
		delete(rl.dualWrite, job.SourceIndex)
	case meta.ReindexStateRunning:
		rl.dualWrite[job.SourceIndex] = job.TargetIndex
	}
	rl.lock.Unlock()
	return nil
}

// MarkFailed records a failure without disabling dual-write, so a retry
// cannot miss writes that arrived after the error.
func (rl *ReindexList) MarkFailed(job *meta.ReindexJob, cause error) error {
	job.State = meta.ReindexStateFailed
	if cause != nil {
		job.Error = cause.Error()
	}
	if err := metadata.Reindex.Set(job); err != nil {
		return err
	}
	rl.lock.Lock()
	rl.jobs[job.ID] = job
	// dual-write deliberately stays enabled for failed jobs
	rl.dualWrite[job.SourceIndex] = job.TargetIndex
	rl.lock.Unlock()
	return nil
}

// Switch atomically points the source logical name at the target index and
// turns dual-write off. This is an in-memory map update plus one durable
// routing write; no index is closed and no on-disk directory is moved, so
// in-flight reads and writes keep working through the whole cutover.
func (rl *ReindexList) Switch(job *meta.ReindexJob) error {
	job.State = meta.ReindexStateSwitched
	job.Error = ""
	if err := metadata.Reindex.Set(job); err != nil {
		return err
	}
	rl.lock.Lock()
	rl.jobs[job.ID] = job
	delete(rl.dualWrite, job.SourceIndex)
	rl.routing[job.SourceIndex] = job.TargetIndex
	routing := make(map[string]string, len(rl.routing))
	for k, v := range rl.routing {
		routing[k] = v
	}
	rl.lock.Unlock()
	return metadata.Reindex.SetRouting(routing)
}

// Resolve maps a logical index name to the physical index that serves it.
// Names without an active migration resolve to themselves.
func (rl *ReindexList) Resolve(name string) string {
	rl.lock.RLock()
	defer rl.lock.RUnlock()
	if physical, ok := rl.routing[name]; ok {
		return physical
	}
	return name
}

// RoutingSnapshot returns a copy of the logical -> physical routing map.
func (rl *ReindexList) RoutingSnapshot() map[string]string {
	rl.lock.RLock()
	defer rl.lock.RUnlock()
	out := make(map[string]string, len(rl.routing))
	for k, v := range rl.routing {
		out[k] = v
	}
	return out
}

// DeleteRouting removes a logical -> physical mapping, used when the index
// behind the logical name is physically deleted.
func (rl *ReindexList) DeleteRouting(logicalName string) error {
	rl.lock.Lock()
	delete(rl.routing, logicalName)
	routing := make(map[string]string, len(rl.routing))
	for k, v := range rl.routing {
		routing[k] = v
	}
	rl.lock.Unlock()
	return metadata.Reindex.SetRouting(routing)
}

// DisplayName returns the logical name clients know for a physical index.
func (rl *ReindexList) DisplayName(physicalName string) string {
	rl.lock.RLock()
	defer rl.lock.RUnlock()
	for logical, physical := range rl.routing {
		if physical == physicalName {
			return logical
		}
	}
	return physicalName
}

// Remove drops all in-memory and persisted state of a job and disables the
// associated dual-write.
func (rl *ReindexList) Remove(jobID string) error {
	rl.lock.Lock()
	job, ok := rl.jobs[jobID]
	if ok {
		delete(rl.jobs, jobID)
		delete(rl.dualWrite, job.SourceIndex)
	}
	rl.lock.Unlock()

	if err := metadata.Reindex.Delete(jobID); err != nil {
		return err
	}
	if !ok {
		return nil
	}
	log.Info().
		Str("source", job.SourceIndex).
		Str("target", job.TargetIndex).
		Msg("reindex job removed")
	return nil
}

// DualWriteTarget returns the migration target for a source index and
// whether dual-write is currently enabled.
func (rl *ReindexList) DualWriteTarget(source string) (string, bool) {
	rl.lock.RLock()
	defer rl.lock.RUnlock()
	target, ok := rl.dualWrite[source]
	return target, ok
}

// IsHidden reports whether a physical index is the in-flight target of a
// migration and therefore must not be exposed as a standalone index. A
// target that has been switched owns its logical name and stays visible.
func (rl *ReindexList) IsHidden(physicalName string) bool {
	rl.lock.RLock()
	defer rl.lock.RUnlock()
	for _, target := range rl.dualWrite {
		if target == physicalName {
			return true
		}
	}
	for _, job := range rl.jobs {
		if job.TargetIndex == physicalName && job.State != meta.ReindexStateSwitched {
			return true
		}
	}
	return false
}

// Job returns a copy of the named job.
func (rl *ReindexList) Job(jobID string) (*meta.ReindexJob, bool) {
	rl.lock.RLock()
	defer rl.lock.RUnlock()
	job, ok := rl.jobs[jobID]
	if !ok {
		return nil, false
	}
	cp := *job
	return &cp, true
}

// JobForSource returns the active job for a source index name.
func (rl *ReindexList) JobForSource(source string) (*meta.ReindexJob, bool) {
	rl.lock.RLock()
	defer rl.lock.RUnlock()
	for _, job := range rl.jobs {
		if job.SourceIndex == source {
			cp := *job
			return &cp, true
		}
	}
	return nil, false
}

// Jobs returns copies of all tracked jobs.
func (rl *ReindexList) Jobs() []*meta.ReindexJob {
	rl.lock.RLock()
	defer rl.lock.RUnlock()
	out := make([]*meta.ReindexJob, 0, len(rl.jobs))
	for _, job := range rl.jobs {
		cp := *job
		out = append(out, &cp)
	}
	return out
}

// init reconstructs migration state before the server starts serving.
func init() {
	if err := ZINC_REINDEX_LIST.Load(); err != nil {
		log.Fatal().Err(err).Msg("Error loading reindex jobs")
	}
}
