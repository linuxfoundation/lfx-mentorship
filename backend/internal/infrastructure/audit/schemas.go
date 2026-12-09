// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package audit

// DefaultSchemas returns the closed snapshot schemas Mentorship publishes
// (specs/002-program-activity-log/data-model.md). A mutation of a type with no schema here is
// refused by the builder.
func DefaultSchemas() []Schema {
	return []Schema{}
}
