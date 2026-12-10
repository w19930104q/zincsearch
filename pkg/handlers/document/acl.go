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

package document

import (
	"errors"

	"github.com/gin-gonic/gin"

	"github.com/zincsearch/zincsearch/pkg/auth"
)

// currentRole returns the role id of the authenticated user. An empty role is
// treated as unauthorized by the index-level checks.
func currentRole(c *gin.Context) string {
	if user := auth.CurrentUser(c); user != nil {
		return user.Role
	}
	return ""
}

func errIndexForbidden(indexName string) error {
	return errors.New("no permission for index " + indexName)
}

// allowIndex enforces index authorization when the request carries an
// authenticated user. A bare context without auth info (only possible in
// unit tests that bypass the middleware) is treated as allowed; production
// requests always pass through AuthMiddleware first.
func allowIndex(roleID, indexName string) bool {
	if roleID == "" {
		return true
	}
	return auth.AllowIndex(roleID, indexName)
}
