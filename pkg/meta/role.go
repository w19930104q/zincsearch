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

import "time"

type Role struct {
	ID         string   `json:"_id"`
	Name       string   `json:"name"`
	Role       string   `json:"role"`
	Permission []string `json:"permission"`
	// Indexes holds the index name patterns the role is allowed to see and
	// operate on. Patterns support "*" (any sequence) and "?" (one character).
	// An empty list means no index is accessible. The built-in admin role
	// bypasses index-level authorization and always has access to every index.
	Indexes   []string  `json:"indexes"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}
