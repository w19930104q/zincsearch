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

package index

import (
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/zincsearch/zincsearch/pkg/core"
	"github.com/zincsearch/zincsearch/pkg/meta"
	"github.com/zincsearch/zincsearch/pkg/zutils"
)

// @Id BackupIndex
// @Summary Backup index
// @security BasicAuth
// @Tags    Index
// @Produce application/x-ndjson
// @Param   index path string true "Index"
// @Success 200 {string} string
// @Failure 400 {object} meta.HTTPResponseError
// @Router /api/index/{index}/_backup [get]
func Backup(c *gin.Context) {
	indexName := c.Param("target")
	index, exists := core.GetIndex(indexName)
	if !exists {
		zutils.GinRenderJSON(c, http.StatusBadRequest, meta.HTTPResponseError{Error: "index " + indexName + " does not exists"})
		return
	}

	c.Header("Content-Type", "application/x-ndjson; charset=utf-8")
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=%s-backup.ndjson", indexName))
	count, err := index.Backup(c.Writer)
	if err != nil {
		zutils.GinRenderJSON(c, http.StatusInternalServerError, meta.HTTPResponseError{Error: err.Error()})
		return
	}
	c.Header("X-Zinc-Document-Count", fmt.Sprintf("%d", count))
}

// @Id RestoreIndex
// @Summary Restore index
// @security BasicAuth
// @Tags    Index
// @Accept  application/x-ndjson
// @Produce json
// @Param   index    path  string true  "Index"
// @Param   replace  query bool   false "Replace an existing index"
// @Param   data     body  string true  "Backup data"
// @Success 200 {object} meta.HTTPResponseRecordCount
// @Failure 400 {object} meta.HTTPResponseError
// @Router /api/index/{index}/_restore [post]
func Restore(c *gin.Context) {
	indexName := c.Param("target")
	replace := c.Query("replace") == "true" || c.Query("replace") == "1"

	result, err := core.RestoreBackup(c.Request.Body, indexName, replace)
	if err != nil {
		zutils.GinRenderJSON(c, http.StatusBadRequest, meta.HTTPResponseError{Error: err.Error()})
		return
	}

	zutils.GinRenderJSON(c, http.StatusOK, meta.HTTPResponseRecordCount{
		Message:     "index restored",
		RecordCount: result.RecordCount,
	})
}
