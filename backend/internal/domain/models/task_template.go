// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package models

import (
	"encoding/json"
	"strings"
)

// TaskTemplate mirrors one item of programs.task_templates JSONB. The service and the activity log
// snapshot both decode stored templates through it, so they read them the same way.
type TaskTemplate struct {
	Name        string           `json:"name"`
	Description *string          `json:"description"`
	SubmitFile  *string          `json:"submitFile"`
	DueDate     *string          `json:"dueDate"`
	Custom      TaskTemplateFlag `json:"custom"`
}

// TaskTemplateFlag is a task template's custom flag. Templates imported before the migration
// normalized them store it as the legacy string "true", "false" or "undefined"; only "true" is set.
type TaskTemplateFlag bool

// UnmarshalJSON accepts a boolean or the legacy string form.
func (f *TaskTemplateFlag) UnmarshalJSON(data []byte) error {
	var value bool
	if err := json.Unmarshal(data, &value); err == nil {
		*f = TaskTemplateFlag(value)
		return nil
	}
	var legacy string
	if err := json.Unmarshal(data, &legacy); err != nil {
		return err
	}
	*f = TaskTemplateFlag(strings.EqualFold(strings.TrimSpace(legacy), "true"))
	return nil
}
