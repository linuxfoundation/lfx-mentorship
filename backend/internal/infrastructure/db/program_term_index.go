// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package db

import (
	"time"

	"github.com/linuxfoundation/lfx-v2-indexer-service/pkg/types"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
)

// auditorRelation is the history relation of every audited Mentorship type, and the access
// relation of the term and member search documents.
const auditorRelation = "auditor"

// ProgramTermIndexDocument is a term's current search document (contracts/audit-events.md).
type ProgramTermIndexDocument struct {
	ID                   string     `json:"id"`
	ProgramUID           string     `json:"program_uid"`
	Name                 string     `json:"name"`
	Status               string     `json:"status"`
	StartDateTime        *time.Time `json:"start_date_time"`
	EndDateTime          *time.Time `json:"end_date_time"`
	ApplicationStartDate *time.Time `json:"application_start_date"`
	ApplicationEndDate   *time.Time `json:"application_end_date"`
	CreatedOn            time.Time  `json:"created_on"`
	UpdatedOn            time.Time  `json:"updated_on"`
}

// NewProgramTermIndexDocument builds a term's search document.
func NewProgramTermIndexDocument(term *models.ProgramTerm) ProgramTermIndexDocument {
	return ProgramTermIndexDocument{
		ID:                   term.ID,
		ProgramUID:           term.ProgramID,
		Name:                 term.Name,
		Status:               string(term.Status),
		StartDateTime:        term.StartDateTime,
		EndDateTime:          term.EndDateTime,
		ApplicationStartDate: term.ApplicationStartDate,
		ApplicationEndDate:   term.ApplicationEndDate,
		CreatedOn:            term.CreatedOn,
		UpdatedOn:            term.UpdatedOn,
	}
}

// NewProgramTermIndexConfig returns a term's indexing config: readable, like its history, by the
// program's auditors only.
func NewProgramTermIndexConfig(term *models.ProgramTerm) *types.IndexingConfig {
	program := programRef(term.ProgramID)
	public := false
	return &types.IndexingConfig{
		ObjectID:             term.ID,
		Public:               &public,
		AccessCheckObject:    program,
		AccessCheckRelation:  auditorRelation,
		HistoryCheckObject:   program,
		HistoryCheckRelation: auditorRelation,
		SortName:             term.Name,
		ParentRefs:           []string{program},
		Tags:                 []string{"status:" + string(term.Status)},
	}
}

func programRef(programID string) string {
	return "mentorship_program:" + programID
}
