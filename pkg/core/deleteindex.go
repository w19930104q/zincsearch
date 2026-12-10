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
	"os"

	"github.com/rs/zerolog/log"

	"github.com/zincsearch/zincsearch/pkg/config"
	"github.com/zincsearch/zincsearch/pkg/metadata"
)

func DeleteIndex(name string) error {
	// 1. Resolve the logical name to the physical index that serves it.
	index, exists := GetIndex(name)
	if !exists {
		// hidden reindex target indexes are not reachable through logical
		// name resolution; allow deleting them by their physical name
		return deletePhysicalIndex(name)
	}

	physicalName := index.GetPhysicalName()

	// deleting the logical name must also remove its routing entry, if any
	if ZINC_REINDEX_LIST.Resolve(name) != name {
		if err := ZINC_REINDEX_LIST.DeleteRouting(name); err != nil {
			log.Error().Err(err).Str("index", name).Msg("failed to remove reindex routing")
		}
	}

	return removePhysicalIndex(physicalName)
}

// deletePhysicalIndex removes an index addressed by its on-disk physical
// name, bypassing logical-name resolution. Used during reindex cleanup.
func deletePhysicalIndex(physicalName string) error {
	ZINC_INDEX_LIST.lock.RLock()
	index, exists := ZINC_INDEX_LIST.Indexes[physicalName]
	ZINC_INDEX_LIST.lock.RUnlock()
	if !exists {
		return errors.New("index " + physicalName + " does not exists")
	}
	return removePhysicalIndex(index.GetPhysicalName())
}

func removePhysicalIndex(physicalName string) error {
	// Close and remove from cache
	ZINC_INDEX_LIST.Delete(physicalName)

	// Physically delete the index directory
	dataPath := config.Global.DataPath
	if err := os.RemoveAll(dataPath + "/" + physicalName); err != nil {
		log.Error().Err(err).Msg("failed to delete index")
	}

	// Delete from metadata
	return metadata.Index.Delete(physicalName)
}
