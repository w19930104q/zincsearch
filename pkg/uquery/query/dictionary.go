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

package query

import (
	"github.com/vcaesar/riot/analysis"

	"github.com/zincsearch/zincsearch/pkg/dictionary"
	zincanalyzer "github.com/zincsearch/zincsearch/pkg/uquery/analysis/analyzer"
)

// withDictionaryAnalyzer appends the request's immutable dictionary filter to
// the resolved query analyzer. An empty dictionary leaves analyzer behavior
// unchanged. When a field has no explicit analyzer, the standard query analyzer
// is used as the base so the dictionary still applies to the default path.
func withDictionaryAnalyzer(analyzer *analysis.Analyzer, snapshot *dictionary.Snapshot) *analysis.Analyzer {
	if snapshot == nil || !snapshot.HasRules() {
		return analyzer
	}
	if analyzer == nil {
		standardAnalyzer, err := zincanalyzer.NewStandardAnalyzer(nil)
		if err != nil || standardAnalyzer == nil {
			return analyzer
		}
		analyzer = standardAnalyzer
	}
	return dictionary.ApplyToAnalyzer(analyzer, snapshot)
}
