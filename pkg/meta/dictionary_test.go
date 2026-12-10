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

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/zincsearch/zincsearch/pkg/zutils/json"
)

func TestIndexSettingsDictionaryAliases(t *testing.T) {
	t.Run("canonical nested dictionary", func(t *testing.T) {
		var settings IndexSettings
		body := `{"number_of_shards":2,"dictionary":{"synonyms":[{"words":["手机","电话"]}],"ignore_words":["促销"]}}`
		require.NoError(t, json.Unmarshal([]byte(body), &settings))
		require.NotNil(t, settings.Dictionary)
		assert.Equal(t, []SynonymGroup{{Words: []string{"手机", "电话"}}}, settings.Dictionary.Synonyms)
		assert.Equal(t, []string{"促销"}, settings.Dictionary.IgnoreWords)
		require.NoError(t, settings.NormalizeDictionary())
		assert.Nil(t, settings.Dictionaries)
	})

	t.Run("top level common aliases", func(t *testing.T) {
		var settings IndexSettings
		body := `{"equivalentWords":[["手机","电话"]],"stopWords":["促销"]}`
		require.NoError(t, json.Unmarshal([]byte(body), &settings))
		require.NotNil(t, settings.Dictionary)
		assert.Equal(t, []SynonymGroup{{Words: []string{"手机", "电话"}}}, settings.Dictionary.Synonyms)
		assert.Equal(t, []string{"促销"}, settings.Dictionary.IgnoreWords)
	})

	t.Run("plural nested alias", func(t *testing.T) {
		var settings IndexSettings
		body := `{"dictionaries":{"synonym":["手机,电话"],"stopwords":["的"]}}`
		require.NoError(t, json.Unmarshal([]byte(body), &settings))
		assert.Nil(t, settings.Dictionary)
		require.NotNil(t, settings.Dictionaries)
		require.NoError(t, settings.NormalizeDictionary())
		require.NotNil(t, settings.Dictionary)
		assert.Equal(t, []SynonymGroup{{Words: []string{"手机", "电话"}}}, settings.Dictionary.Synonyms)
		assert.Equal(t, []string{"的"}, settings.Dictionary.IgnoreWords)
	})
}
