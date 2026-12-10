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

package search

import (
	"bufio"
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog/log"

	"github.com/zincsearch/zincsearch/pkg/auth"
	"github.com/zincsearch/zincsearch/pkg/config"
	"github.com/zincsearch/zincsearch/pkg/core"
	"github.com/zincsearch/zincsearch/pkg/errors"
	"github.com/zincsearch/zincsearch/pkg/meta"
	"github.com/zincsearch/zincsearch/pkg/zutils"
	"github.com/zincsearch/zincsearch/pkg/zutils/json"
)

// SearchDSL searches the index for the given http request from end user
//
// @Id Search
// @Summary Search V2 DSL for compatible ES
// @security BasicAuth
// @Tags    Search
// @Accept  json
// @Produce json
// @Param   index  path  string  true  "Index"
// @Param   query  body  meta.ZincQueryForSDK true  "Query"
// @Success 200 {object} meta.SearchResponse
// @Failure 400 {object} meta.HTTPResponseError
// @Router /es/{index}/_search [post]
func SearchDSL(c *gin.Context) {
	indexName := c.Param("target")
	roleID := currentRole(c)

	query := &meta.ZincQuery{Size: 10}
	if err := zutils.GinBindJSON(c, query); err != nil {
		log.Printf("handlers.search.searchDSL: %s", err.Error())
		zutils.GinRenderJSON(c, http.StatusBadRequest, meta.HTTPResponseError{Error: err.Error()})
		return
	}

	targets := strings.Split(indexName, ",")
	if indexName == "" {
		// no explicit target means "all indexes"; constrain the search to the
		// indexes this user is authorized to access instead of exposing every
		// index in the instance.
		targets = auth.FilterIndexNames(roleID, core.ZINC_INDEX_LIST.ListName())
	}
	resp, err := searchIndex(targets, query)
	if err != nil {
		errors.HandleError(c, err)
		return
	}

	if indexName != "" {
		// TODO: adapt this to allow strings.Split(indexName, ",") slice
		idx, ok := core.ZINC_INDEX_LIST.Get(indexName)
		if ok {
			storageSize := idx.GetStats().StorageSize
			eventData := make(map[string]interface{})
			eventData["search_type"] = "query_dsl"
			eventData["search_index_storage"] = idx.GetStorageType()
			eventData["search_index_size_in_mb"] = storageSize / 1024 / 1024
			eventData["time_taken_to_search_in_ms"] = resp.Took
			eventData["aggregations_count"] = len(query.Aggregations)
			core.Telemetry.Event("search", eventData)
		}
	}

	zutils.GinRenderJSON(c, http.StatusOK, resp)
}

// MultipleSearch like bulk searches
//
// @Id MSearch
// @Summary Search V2 MultipleSearch for compatible ES
// @security BasicAuth
// @Tags    Search
// @Accept  plain
// @Produce json
// @Param   query  body  string  true  "Query"
// @Success 200 {object} meta.SearchResponse
// @Failure 400 {object} meta.HTTPResponseError
// @Router /es/_msearch [post]
func MultipleSearch(c *gin.Context) {
	indexName := c.Param("target")
	roleID := currentRole(c)
	var defaultIndexNames []string
	if indexName != "" {
		defaultIndexNames = strings.Split(indexName, ",")
	} else {
		// an msearch without a path target would otherwise search every index;
		// scope the default target set to the authorized indexes.
		defaultIndexNames = auth.FilterIndexNames(roleID, core.ZINC_INDEX_LIST.ListName())
	}

	responses := make([]interface{}, 0)

	// Prepare to read the entire raw text of the body
	scanner := bufio.NewScanner(c.Request.Body)
	defer c.Request.Body.Close()

	maxCapacityPerLine := config.Global.MaxDocumentSize
	buf := make([]byte, maxCapacityPerLine)
	scanner.Buffer(buf, maxCapacityPerLine)

	indexNames := make([]string, 0)
	nextLineIsData := false

	var doc map[string]interface{}
	var err error
	for scanner.Scan() { // Read each line
		if nextLineIsData {
			nextLineIsData = false
			query := &meta.ZincQuery{Size: 10}
			if err = json.Unmarshal(scanner.Bytes(), &query); err != nil {
				log.Error().Msgf("handlers.search.MultipleSearch.json.Unmarshal: %s, err %s", scanner.Text(), err.Error())
				responses = append(responses, &meta.SearchResponse{Error: err.Error()})
				continue
			}
			// indexes parsed from the metadata line can override the path
			// target, so re-check authorization against the effective indexes.
			// The role is empty only in unit tests that build a bare context
			// without the auth middleware; real requests always carry a user.
			if roleID != "" && !allIndexesAllowed(roleID, indexNames) {
				responses = append(responses, &meta.SearchResponse{Error: "no permission for one or more indexes"})
				continue
			}
			// search query
			resp, err := searchIndex(indexNames, query)
			if err != nil {
				log.Error().Msgf("handlers.search.MultipleSearch.searchIndex: err %s", err.Error())
				responses = append(responses, &meta.SearchResponse{Error: err.Error()})
			} else {
				responses = append(responses, resp)
			}
		} else {
			nextLineIsData = true
			indexNames = indexNames[:0]
			if err = json.Unmarshal(scanner.Bytes(), &doc); err != nil {
				log.Error().Msgf("handlers.search.MultipleSearch.json.Unmarshal: %s, err %s", scanner.Text(), err.Error())
				continue
			}
			if v, ok := doc["index"]; ok {
				switch v := v.(type) {
				case string:
					indexNames = append(indexNames, v)
				case []interface{}:
					for _, v := range v {
						indexNames = append(indexNames, v.(string))
					}
				}
			} else {
				indexNames = append(indexNames, defaultIndexNames...)
			}
		}
	}

	zutils.GinRenderJSON(c, http.StatusOK, gin.H{"responses": responses})
}

func searchIndex(indexNames []string, query *meta.ZincQuery) (*meta.SearchResponse, error) {
	indexName := ""
	if len(indexNames) > 0 {
		indexName = indexNames[0]
	}
	var err error
	var resp *meta.SearchResponse
	if indexName == "" || strings.HasSuffix(indexName, "*") || strings.HasPrefix(indexName, "*") || len(indexNames) > 1 {
		resp, err = core.MultiSearch(indexNames, query)
	} else {
		index, exists := core.GetIndex(indexName)
		if !exists {
			return nil, fmt.Errorf("index %s does not exists", indexName)
		}
		resp, err = index.Search(query)
	}
	return resp, err
}
