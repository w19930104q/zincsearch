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
	"time"

	"github.com/stretchr/testify/assert"
)

func TestRetentionPolicy(t *testing.T) {
	t.Run("enabled", func(t *testing.T) {
		var nilPolicy *RetentionPolicy
		assert.False(t, nilPolicy.Enabled())
		assert.False(t, (&RetentionPolicy{}).Enabled())
		assert.True(t, (&RetentionPolicy{MaxAge: "1h"}).Enabled())
		assert.True(t, (&RetentionPolicy{MaxDocs: 100}).Enabled())
	})

	t.Run("time field default", func(t *testing.T) {
		p := &RetentionPolicy{}
		assert.Equal(t, TimeFieldName, p.GetTimeField())
		p.TimeField = "created_at"
		assert.Equal(t, "created_at", p.GetTimeField())
	})

	t.Run("max age duration", func(t *testing.T) {
		p := &RetentionPolicy{}
		d, err := p.MaxAgeDuration()
		assert.NoError(t, err)
		assert.Equal(t, time.Duration(0), d)

		p.MaxAge = "168h"
		d, err = p.MaxAgeDuration()
		assert.NoError(t, err)
		assert.Equal(t, 168*time.Hour, d)

		p.MaxAge = "not-a-duration"
		_, err = p.MaxAgeDuration()
		assert.Error(t, err)

		p.MaxAge = "-1h"
		_, err = p.MaxAgeDuration()
		assert.Error(t, err)
	})

	t.Run("validate", func(t *testing.T) {
		var nilPolicy *RetentionPolicy
		assert.NoError(t, nilPolicy.Validate())
		assert.NoError(t, (&RetentionPolicy{MaxAge: "1h", MaxDocs: 10}).Validate())
		assert.Error(t, (&RetentionPolicy{MaxAge: "abc"}).Validate())
	})
}
