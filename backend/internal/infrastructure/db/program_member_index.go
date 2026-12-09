// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package db

import (
	"time"

	"github.com/linuxfoundation/lfx-v2-indexer-service/pkg/types"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
)

// ProgramMemberIndexDocument is a membership's current search document (contracts/audit-events.md).
// It carries no email address.
type ProgramMemberIndexDocument struct {
	ID         string    `json:"id"`
	ProgramUID string    `json:"program_uid"`
	MemberType string    `json:"member_type"`
	Status     *string   `json:"status"`
	Username   *string   `json:"username"`
	CreatedOn  time.Time `json:"created_on"`
	UpdatedOn  time.Time `json:"updated_on"`
}

// NewProgramMemberIndexDocument builds a membership's search document.
func NewProgramMemberIndexDocument(member *models.ProgramMember, username *string) ProgramMemberIndexDocument {
	snapshot := models.NewProgramMemberSnapshot(member, username)
	return ProgramMemberIndexDocument{
		ID:         member.ID,
		ProgramUID: member.ProgramID,
		MemberType: snapshot.MemberType,
		Status:     snapshot.Status,
		Username:   username,
		CreatedOn:  member.CreatedOn,
		UpdatedOn:  member.UpdatedOn,
	}
}

// NewProgramMemberIndexConfig returns a membership's indexing config: readable, like its history,
// by the program's auditors only.
func NewProgramMemberIndexConfig(member *models.ProgramMember) *types.IndexingConfig {
	program := programRef(member.ProgramID)
	public := false
	tags := []string{"member_type:" + string(member.MemberType)}
	if member.Status != nil {
		tags = append(tags, "status:"+string(*member.Status))
	}
	return &types.IndexingConfig{
		ObjectID:             member.ID,
		Public:               &public,
		AccessCheckObject:    program,
		AccessCheckRelation:  auditorRelation,
		HistoryCheckObject:   program,
		HistoryCheckRelation: auditorRelation,
		ParentRefs:           []string{program},
		Tags:                 tags,
	}
}
