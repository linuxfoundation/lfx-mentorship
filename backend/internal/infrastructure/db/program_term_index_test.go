// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package db

import (
	"testing"
	"time"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
)

func TestProgramTermIndexDocumentAndConfig(t *testing.T) {
	end := time.Date(2027, 1, 24, 0, 0, 0, 0, time.UTC)
	term := &models.ProgramTerm{ID: "t1", ProgramID: "p1", Name: "2027 Term 1", Status: models.ProgramTermStatusOpen, ApplicationEndDate: &end}
	doc := NewProgramTermIndexDocument(term)
	if doc.ID != "t1" || doc.ProgramUID != "p1" || doc.Status != "open" || doc.ApplicationEndDate != &end {
		t.Fatalf("document = %+v", doc)
	}
	config := NewProgramTermIndexConfig(term)
	if config.ObjectID != "t1" || config.AccessCheckObject != "mentorship_program:p1" || config.AccessCheckRelation != "auditor" ||
		config.HistoryCheckObject != "mentorship_program:p1" || config.HistoryCheckRelation != "auditor" {
		t.Fatalf("config = %+v", config)
	}
	if config.Public == nil || *config.Public || len(config.ParentRefs) != 1 || config.ParentRefs[0] != "mentorship_program:p1" || config.Tags[0] != "status:open" {
		t.Fatalf("config = %+v", config)
	}
}
