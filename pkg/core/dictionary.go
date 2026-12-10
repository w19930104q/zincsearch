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
	"github.com/zincsearch/zincsearch/pkg/dictionary"
	"github.com/zincsearch/zincsearch/pkg/meta"
)

// GetDictionaryConfig returns the persisted complete dictionary package.
func (index *Index) GetDictionaryConfig() *meta.DictionaryConfig {
	index.lock.RLock()
	defer index.lock.RUnlock()
	if index.ref.Settings == nil {
		return nil
	}
	return index.ref.Settings.Dictionary
}

// DictionarySnapshot returns the current immutable query dictionary version.
// It never returns nil; callers can pass it directly to query construction.
func (index *Index) DictionarySnapshot() *dictionary.Snapshot {
	if index.dictionaryStore == nil {
		return dictionary.EmptySnapshot()
	}
	return index.dictionaryStore.Snapshot()
}

// ReplaceDictionary validates and persists a complete dictionary package and
// only then atomically publishes the new snapshot. Serialization ensures two
// whole-package updates cannot publish out of order. A persistence failure
// restores the previous metadata configuration and leaves query snapshots on
// the old version.
func (index *Index) ReplaceDictionary(config *meta.DictionaryConfig) (*dictionary.Snapshot, error) {
	if config == nil {
		return index.DictionarySnapshot(), nil
	}
	if _, err := config.Normalize(); err != nil {
		return nil, err
	}

	snapshot, err := dictionary.NewSnapshot(config)
	if err != nil {
		return nil, err
	}

	index.dictionaryUpdateMu.Lock()
	defer index.dictionaryUpdateMu.Unlock()

	if index.dictionaryStore == nil {
		store, storeErr := dictionary.NewStore(nil)
		if storeErr != nil {
			return nil, storeErr
		}
		index.dictionaryStore = store
	}

	index.lock.Lock()
	if index.ref.Settings == nil {
		index.ref.Settings = new(meta.IndexSettings)
	}
	previous := index.ref.Settings.Dictionary
	index.ref.Settings.Dictionary = config
	index.lock.Unlock()

	if err := StoreIndex(index); err != nil {
		index.lock.Lock()
		index.ref.Settings.Dictionary = previous
		index.lock.Unlock()
		return nil, err
	}

	index.dictionaryStore.Publish(snapshot)
	return snapshot, nil
}
