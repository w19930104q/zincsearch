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
	"sync/atomic"

	"github.com/zincsearch/zincsearch/pkg/errors"
)

// WriteWAL appends an entry to the shard WAL under walMu, so the append
// cannot interleave with the background consumer's truncate cycle.
func (s *IndexShard) WriteWAL(data []byte) error {
	s.walMu.Lock()
	err := s.wal.Write(data)
	s.walMu.Unlock()
	return err
}

// PendingWALEntries reports how many WAL records the background consumer
// has not applied to the searchable shard yet. A shard without an open WAL
// has no pending records.
func (s *IndexShard) PendingWALEntries() (uint64, error) {
	if atomic.LoadUint64(&s.open) == 0 {
		return 0, nil
	}

	// Serialise against the background consumer (which writes the redo log and
	// truncates the WAL under the same lock) to avoid a data race.
	s.walMu.Lock()
	defer s.walMu.Unlock()

	s.lock.RLock()
	walLog := s.wal
	s.lock.RUnlock()
	if walLog == nil {
		return 0, nil
	}

	last, err := walLog.LastIndex()
	if err != nil {
		return 0, err
	}
	if last == 0 {
		return 0, nil
	}

	// RedoActionWrite records the highest WAL id the consumer has applied and
	// made searchable. Comparing against the WAL tail is more accurate than
	// the raw segment length because the WAL always retains at least one
	// truncated entry.
	_, consumed, err := s.readRedoLog(RedoActionWrite)
	if err != nil {
		if err.Error() == errors.ErrNotFound.Error() {
			// The consumer has not committed anything yet. Returning the
			// tail plus one guarantees a non-zero "pending" result even when
			// last is 0, so waitForWALConsumed cannot mistake an unstarted
			// consumer for a fully drained WAL.
			return last + 1, nil
		}
		return 0, err
	}
	if consumed >= last {
		return 0, nil
	}
	return last - consumed, nil
}
