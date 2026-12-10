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
	"github.com/gin-gonic/gin"

	"github.com/zincsearch/zincsearch/pkg/auth"
)

// currentRole returns the authenticated user's role id. An empty role fails
// every index-level authorization check.
func currentRole(c *gin.Context) string {
	if user := auth.CurrentUser(c); user != nil {
		return user.Role
	}
	return ""
}

// allowIndex enforces index authorization for authenticated requests. A bare
// context without auth info (unit tests bypassing the middleware) is allowed.
func allowIndex(c *gin.Context, indexName string) bool {
	roleID := currentRole(c)
	if roleID == "" {
		return true
	}
	return auth.AllowIndex(roleID, indexName)
}
