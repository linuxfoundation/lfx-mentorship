// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

// Command outbox-repair requeues outbox rows for normal relay delivery:
//
//	outbox-repair --outbox fga|index --object-type <type> --object-uid <uid> [--relation r --username u]
//	    requeues one exact dead-letter marker;
//	outbox-repair --outbox audit --event-id <id>
//	    requeues one retained audit event, dead_letter or sent;
//	outbox-repair --outbox audit --program <uid> --since <RFC 3339 time>
//	    requeues every retained audit event of a program captured from that time, to reconcile
//	    after an indexer exhausted-delivery alert.
//
// A requeued audit event keeps its original event ID and content; the relay attaches fresh
// authentication when it sends it (spec FR-008a, research R12).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"time"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/infrastructure/db"
)

func main() {
	outbox := flag.String("outbox", "", "outbox to repair: fga, index or audit")
	objectType := flag.String("object-type", "", "exact object type (fga, index)")
	objectUID := flag.String("object-uid", "", "exact object UID (fga, index)")
	relation := flag.String("relation", "", "exact FGA membership relation")
	username := flag.String("username", "", "exact FGA membership username")
	eventID := flag.String("event-id", "", "audit event ID to requeue (audit)")
	program := flag.String("program", "", "program UID whose audit events to requeue (audit)")
	since := flag.String("since", "", "RFC 3339 time from which to requeue the program's audit events (audit)")
	flag.Parse()

	var audit auditRequest
	switch *outbox {
	case "fga", "index":
		if *objectType == "" || *objectUID == "" {
			log.Fatal("--object-type and --object-uid are required")
		}
		if *eventID != "" || *program != "" || *since != "" {
			log.Fatal("--event-id, --program and --since are only valid for the audit outbox")
		}
	case "audit":
		if *objectType != "" || *objectUID != "" || *relation != "" || *username != "" {
			log.Fatal("--object-type, --object-uid, --relation and --username are not valid for the audit outbox")
		}
		var err error
		if audit, err = parseAuditRequest(*eventID, *program, *since); err != nil {
			log.Fatal(err)
		}
	default:
		log.Fatalf("unsupported --outbox %q: use fga, index or audit", *outbox)
	}

	ctx := context.Background()
	pool, err := db.NewPool(ctx, db.PoolConfig{MaxConns: 2})
	if err != nil {
		log.Fatalf("database pool: %v", err)
	}
	defer pool.Close()

	if *outbox == "audit" {
		result, err := repairAudit(ctx, db.NewAuditOutboxRepository(pool), audit)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(result)
		return
	}

	var requeued bool
	switch *outbox {
	case "fga":
		if (*relation == "") != (*username == "") {
			log.Fatal("--relation and --username must be provided together")
		}
		requeued, err = db.NewFGAOutboxRepository(pool).RequeueDeadLetter(ctx, *objectType, *objectUID, *relation, *username)
	case "index":
		if *relation != "" || *username != "" {
			log.Fatal("--relation and --username are only valid for the FGA outbox")
		}
		requeued, err = db.NewIndexOutboxRepository(pool).RequeueDeadLetter(ctx, *objectType, *objectUID)
	}
	if err != nil {
		log.Fatal(err)
	}
	if !requeued {
		log.Fatalf("no matching dead-letter marker for %s:%s in %s outbox", *objectType, *objectUID, *outbox)
	}

	fmt.Printf("requeued %s dead-letter marker for %s:%s\n", *outbox, *objectType, *objectUID)
}

// auditRequest selects the audit events to requeue: one event, or a program's events since a time.
type auditRequest struct {
	eventID    string
	programUID string
	since      time.Time
}

func parseAuditRequest(eventID, programUID, since string) (auditRequest, error) {
	switch {
	case eventID != "" && (programUID != "" || since != ""):
		return auditRequest{}, errors.New("--event-id cannot be combined with --program or --since")
	case eventID != "":
		return auditRequest{eventID: eventID}, nil
	case programUID == "" || since == "":
		return auditRequest{}, errors.New("the audit outbox needs --event-id, or --program with --since")
	}
	from, err := time.Parse(time.RFC3339, since)
	if err != nil {
		return auditRequest{}, fmt.Errorf("--since must be an RFC 3339 time, for example 2026-12-09T15:00:00Z: %w", err)
	}
	return auditRequest{programUID: programUID, since: from}, nil
}

// auditRequeuer is the part of the audit outbox the repair uses.
type auditRequeuer interface {
	Requeue(ctx context.Context, eventID string) (bool, error)
	RequeueProgramSince(ctx context.Context, programUID string, since time.Time) (int64, error)
}

// repairAudit requeues the selected audit events and describes what it did. Requeuing one event
// that is not retained as dead_letter or sent is an error, so a mistyped ID is not mistaken for
// a repair.
func repairAudit(ctx context.Context, outbox auditRequeuer, req auditRequest) (string, error) {
	if req.eventID != "" {
		requeued, err := outbox.Requeue(ctx, req.eventID)
		if err != nil {
			return "", err
		}
		if !requeued {
			return "", fmt.Errorf("no retained dead_letter or sent audit event %s", req.eventID)
		}
		return fmt.Sprintf("requeued audit event %s", req.eventID), nil
	}
	n, err := outbox.RequeueProgramSince(ctx, req.programUID, req.since)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("requeued %d audit events of program %s captured since %s", n, req.programUID, req.since.Format(time.RFC3339)), nil
}
