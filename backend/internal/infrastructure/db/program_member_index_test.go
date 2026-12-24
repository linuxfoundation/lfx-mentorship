// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package db

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
)

func TestProgramMemberIndexDocumentAndConfig(t *testing.T) {
	approved := models.ProgramMemberStatusApproved
	email := "mentor@example.org"
	username := "jdoe"
	member := &models.ProgramMember{ID: "m1", ProgramID: "p1", MemberType: models.MemberTypeMentor, Status: &approved, Email: &email}
	doc := NewProgramMemberIndexDocument(member, &username)
	data, _ := json.Marshal(doc)
	if strings.Contains(string(data), "@") || doc.ProgramUID != "p1" || *doc.Status != "approved" || *doc.Username != "jdoe" {
		t.Fatalf("document = %s; want no email", data)
	}
	config := NewProgramMemberIndexConfig(member)
	if config.AccessCheckObject != "mentorship_program:p1" || config.AccessCheckRelation != "auditor" || config.HistoryCheckRelation != "auditor" ||
		len(config.Tags) != 2 || config.Tags[1] != "status:approved" || *config.Public {
		t.Fatalf("config = %+v", config)
	}
	if tags := NewProgramMemberIndexConfig(&models.ProgramMember{ID: "m2", ProgramID: "p1", MemberType: models.MemberTypeMentor}).Tags; len(tags) != 1 {
		t.Fatalf("a member with no status has tags %v; want only member_type", tags)
	}
}
