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

package metadata

import (
	"strings"

	"github.com/zincsearch/zincsearch/pkg/meta"
	"github.com/zincsearch/zincsearch/pkg/zutils/json"
)

type reindex struct{}

// Reindex persists online reindex jobs so an interrupted migration can be
// safely resumed or cleaned up after a restart.
var Reindex = new(reindex)

func (t *reindex) List() ([]*meta.ReindexJob, error) {
	data, err := db.List(t.key(""), 0, 0)
	if err != nil {
		return nil, err
	}
	jobs := make([]*meta.ReindexJob, 0, len(data))
	for _, d := range data {
		job := new(meta.ReindexJob)
		if err := json.Unmarshal(d, job); err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, nil
}

func (t *reindex) Get(id string) (*meta.ReindexJob, error) {
	data, err := db.Get(t.key(id))
	if err != nil {
		return nil, err
	}
	job := new(meta.ReindexJob)
	err = json.Unmarshal(data, job)
	return job, err
}

func (t *reindex) Set(job *meta.ReindexJob) error {
	data, err := json.Marshal(job)
	if err != nil {
		return err
	}
	return db.Set(t.key(job.ID), data)
}

func (t *reindex) Delete(id string) error {
	return db.Delete(t.key(id))
}

func (t *reindex) key(id string) string {
	return "/reindex/" + id
}

// routingKey stores the long-lived logical -> physical index name mapping.
const routingKey = "/reindex/routing"

func (t *reindex) SetRouting(routing map[string]string) error {
	data, err := json.Marshal(routing)
	if err != nil {
		return err
	}
	return db.Set(routingKey, data)
}

func (t *reindex) GetRouting() (map[string]string, error) {
	data, err := db.Get(routingKey)
	if err != nil {
		if strings.Contains(err.Error(), "not found") || err.Error() == ErrorKeyNotExists.Error() {
			return map[string]string{}, nil
		}
		return nil, err
	}
	routing := map[string]string{}
	if len(data) > 0 {
		err = json.Unmarshal(data, &routing)
	}
	return routing, err
}
