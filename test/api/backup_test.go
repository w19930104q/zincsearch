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

package api

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIndexBackupRestore(t *testing.T) {
	sourceIndex := "backup_source_index"
	targetIndex := "backup_target_index"

	request("DELETE", "/api/index/"+sourceIndex, nil)
	request("DELETE", "/api/index/"+targetIndex, nil)

	createResp := request("PUT", "/api/index/"+sourceIndex, strings.NewReader(`{
		"mappings": {
			"properties": {
				"name": {"type": "keyword"}
			}
		}
	}`))
	require.Equal(t, http.StatusOK, createResp.Code)

	bulkBody := strings.NewReader(`{"index": {"_id": "doc-1"}}` + "\n" +
		`{"name":"alpha"}` + "\n" +
		`{"index": {"_id": "doc-2"}}` + "\n" +
		`{"name":"beta"}` + "\n")
	bulkResp := request("POST", "/api/"+sourceIndex+"/_bulk", bulkBody)
	require.Equal(t, http.StatusOK, bulkResp.Code)
	waitForDocument(t, sourceIndex, "doc-2")

	backupResp := request("GET", "/api/index/"+sourceIndex+"/_backup", nil)
	require.Equal(t, http.StatusOK, backupResp.Code)
	assert.Equal(t, "application/x-ndjson; charset=utf-8", backupResp.Header().Get("Content-Type"))
	backup := backupResp.Body.Bytes()
	assert.Contains(t, string(backup), `"kind":"zincsearch-index-backup"`)
	assert.Contains(t, string(backup), `"name":{"type":"keyword"`)
	assert.Contains(t, string(backup), `"_id":"doc-1"`)

	restoreResp := request("POST", "/api/index/"+targetIndex+"/_restore", bytes.NewReader(backup))
	require.Equal(t, http.StatusOK, restoreResp.Code)
	assert.Contains(t, restoreResp.Body.String(), `"record_count":2`)

	getResp := request("GET", "/api/"+targetIndex+"/_doc/doc-1", nil)
	require.Equal(t, http.StatusOK, getResp.Code)
	assert.Contains(t, getResp.Body.String(), `"alpha"`)

	searchResp := request("POST", "/api/"+targetIndex+"/_search", strings.NewReader(`{
		"search_type": "matchall",
		"query": {"term": ""}
	}`))
	require.Equal(t, http.StatusOK, searchResp.Code)
	assert.Contains(t, searchResp.Body.String(), `"value":2`)

	duplicateResp := request("POST", "/api/index/"+targetIndex+"/_restore", bytes.NewReader(backup))
	assert.Equal(t, http.StatusBadRequest, duplicateResp.Code)

	replaceResp := request("POST", "/api/index/"+targetIndex+"/_restore?replace=true", bytes.NewReader(backup))
	require.Equal(t, http.StatusOK, replaceResp.Code)

	assert.Equal(t, http.StatusOK, request("DELETE", "/api/index/"+sourceIndex, nil).Code)
	assert.Equal(t, http.StatusOK, request("DELETE", "/api/index/"+targetIndex, nil).Code)
}
