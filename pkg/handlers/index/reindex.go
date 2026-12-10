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
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/zincsearch/zincsearch/pkg/core"
	"github.com/zincsearch/zincsearch/pkg/meta"
	"github.com/zincsearch/zincsearch/pkg/uquery/mappings"
	"github.com/zincsearch/zincsearch/pkg/zutils"
)

// @Id Reindex
// @Summary Online reindex: change index mappings without downtime
// @security BasicAuth
// @Tags    Index
// @Accept  json
// @Produce json
// @Param   index path  string             true  "Index"
// @Param   mapping body meta.ReindexRequest true "Reindex request with target mappings"
// @Success 200 {object} meta.ReindexResponse
// @Failure 400 {object} meta.HTTPResponseError
// @Failure 500 {object} meta.HTTPResponseError
// @Router /api/{index}/_reindex [post]
//
// The source index keeps serving searches and writes while its documents are
// copied to a new index carrying the target mappings. Incoming writes are
// mirrored to both indexes, the switch is atomic and a failed job can be
// retried or aborted safely.
func Reindex(c *gin.Context) {
	indexName := c.Param("target")
	if indexName == "" {
		zutils.GinRenderJSON(c, http.StatusBadRequest, meta.HTTPResponseError{Error: "index name should be not empty"})
		return
	}

	var req meta.ReindexRequest
	if err := zutils.GinBindJSON(c, &req); err != nil {
		zutils.GinRenderJSON(c, http.StatusBadRequest, meta.HTTPResponseError{Error: err.Error()})
		return
	}

	mappingData := req.Mappings
	if len(mappingData) == 0 {
		// allow the caller to send a plain mapping document:
		// {"properties": {...}}
		mappingData = map[string]interface{}{"properties": req.Properties}
	}

	targetMappings, err := mappings.Request(nil, mappingData)
	if err != nil {
		zutils.GinRenderJSON(c, http.StatusBadRequest, meta.HTTPResponseError{Error: err.Error()})
		return
	}

	job, err := core.StartReindex(indexName, targetMappings, req.TargetIndex)
	if err != nil {
		zutils.GinRenderJSON(c, http.StatusBadRequest, meta.HTTPResponseError{Error: err.Error()})
		return
	}

	zutils.GinRenderJSON(c, http.StatusOK, meta.ReindexResponse{
		Message:     "reindex completed",
		ID:          job.ID,
		SourceIndex: indexName,
		TargetIndex: job.TargetIndex,
		State:       job.State,
		CopiedDocs:  job.CopiedDocs,
		TotalDocs:   job.TotalDocs,
	})
}

// @Id ListReindex
// @Summary List online reindex jobs
// @security BasicAuth
// @Tags    Index
// @Produce json
// @Success 200 {object} map[string][]meta.ReindexJob
// @Router /api/_reindex [get]
func ListReindex(c *gin.Context) {
	jobs := core.ZINC_REINDEX_LIST.Jobs()
	if jobs == nil {
		jobs = []*meta.ReindexJob{}
	}
	zutils.GinRenderJSON(c, http.StatusOK, gin.H{"list": jobs})
}

// @Id GetReindex
// @Summary Get one online reindex job
// @security BasicAuth
// @Tags    Index
// @Produce json
// @Param   id path string true "Reindex job id"
// @Success 200 {object} meta.ReindexJob
// @Failure 400 {object} meta.HTTPResponseError
// @Router /api/_reindex/{id} [get]
func GetReindex(c *gin.Context) {
	jobID := c.Param("id")
	job, ok := core.ZINC_REINDEX_LIST.Job(jobID)
	if !ok {
		zutils.GinRenderJSON(c, http.StatusBadRequest, meta.HTTPResponseError{Error: "reindex job " + jobID + " does not exists"})
		return
	}
	zutils.GinRenderJSON(c, http.StatusOK, job)
}

// @Id AbortReindex
// @Summary Abort an online reindex job and discard its target index
// @security BasicAuth
// @Tags    Index
// @Produce json
// @Param   id path string true "Reindex job id"
// @Success 200 {object} meta.HTTPResponse
// @Failure 400 {object} meta.HTTPResponseError
// @Router /api/_reindex/{id} [delete]
func AbortReindex(c *gin.Context) {
	jobID := c.Param("id")
	if err := core.AbortReindex(jobID); err != nil {
		zutils.GinRenderJSON(c, http.StatusBadRequest, meta.HTTPResponseError{Error: err.Error()})
		return
	}
	zutils.GinRenderJSON(c, http.StatusOK, meta.HTTPResponse{Message: "reindex job aborted"})
}
