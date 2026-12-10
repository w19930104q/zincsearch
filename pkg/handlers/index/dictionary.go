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
	"bytes"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/zincsearch/zincsearch/pkg/core"
	"github.com/zincsearch/zincsearch/pkg/meta"
	"github.com/zincsearch/zincsearch/pkg/zutils/json"
)

// DictionaryResponse exposes the canonical package both under dictionary and
// as top-level synonyms/ignore_words fields for simple operators and samples.
type DictionaryResponse struct {
	Message    string                 `json:"message,omitempty"`
	Index      string                 `json:"index"`
	Dictionary *meta.DictionaryConfig `json:"dictionary"`
	Revision   int64                  `json:"revision,omitempty"`
	*meta.DictionaryConfig
}

// @Id GetIndexDictionary
// @Summary Get index query dictionary
// @security BasicAuth
// @Tags    Index
// @Produce json
// @Param   index path string true "Index"
// @Success 200 {object} DictionaryResponse
// @Failure 400 {object} meta.HTTPResponseError
// @Router /api/{index}/_dictionary [get]
func GetDictionary(c *gin.Context) {
	indexName := c.Param("target")
	index, exists := core.GetIndex(indexName)
	if !exists {
		c.JSON(http.StatusBadRequest, meta.HTTPResponseError{Error: "index " + indexName + " does not exists"})
		return
	}

	config := index.GetDictionaryConfig()
	if config == nil {
		config = &meta.DictionaryConfig{}
	}
	c.JSON(http.StatusOK, DictionaryResponse{
		Index:            indexName,
		Dictionary:       config,
		DictionaryConfig: config,
	})
}

// @Id PutIndexDictionary
// @Summary Replace the complete index query dictionary package
// @security BasicAuth
// @Tags    Index
// @Accept  json
// @Produce json
// @Param   index     path string             true "Index"
// @Param   dictionary body meta.DictionaryConfig true "Complete synonym and ignore-word package"
// @Success 200 {object} DictionaryResponse
// @Failure 400 {object} meta.HTTPResponseError
// @Failure 500 {object} meta.HTTPResponseError
// @Router /api/{index}/_dictionary [put]
func PutDictionary(c *gin.Context) {
	indexName := c.Param("target")
	if indexName == "" {
		c.JSON(http.StatusBadRequest, meta.HTTPResponseError{Error: "index.name should be not empty"})
		return
	}

	index, exists := core.GetIndex(indexName)
	if !exists {
		c.JSON(http.StatusBadRequest, meta.HTTPResponseError{Error: "index " + indexName + " does not exists"})
		return
	}

	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		c.JSON(http.StatusBadRequest, meta.HTTPResponseError{Error: err.Error()})
		return
	}

	var raw any
	if len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, &raw); err != nil {
			c.JSON(http.StatusBadRequest, meta.HTTPResponseError{Error: err.Error()})
			return
		}
	}
	config, err := meta.ParseDictionaryConfig(raw)
	if err != nil {
		c.JSON(http.StatusBadRequest, meta.HTTPResponseError{Error: err.Error()})
		return
	}

	snapshot, err := index.ReplaceDictionary(config)
	if err != nil {
		c.JSON(http.StatusInternalServerError, meta.HTTPResponseError{Error: err.Error()})
		return
	}

	published := snapshot.Config()
	c.JSON(http.StatusOK, DictionaryResponse{
		Message:          "ok",
		Index:            indexName,
		Dictionary:       published,
		Revision:         snapshot.Revision(),
		DictionaryConfig: published,
	})
}
