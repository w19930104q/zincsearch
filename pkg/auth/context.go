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

package auth

import (
	"github.com/gin-gonic/gin"

	"github.com/zincsearch/zincsearch/pkg/meta"
)

// CurrentUserContextKey is the gin context key under which the authenticated
// user is stored by the authentication middleware.
const CurrentUserContextKey = "currentUser"

// SetCurrentUser stores the authenticated user on the request context.
func SetCurrentUser(c *gin.Context, user *meta.User) {
	c.Set(CurrentUserContextKey, user)
}

// CurrentUser returns the authenticated user stored on the request context.
func CurrentUser(c *gin.Context) *meta.User {
	value, ok := c.Get(CurrentUserContextKey)
	if !ok {
		return nil
	}
	user, ok := value.(*meta.User)
	if !ok {
		return nil
	}
	return user
}
