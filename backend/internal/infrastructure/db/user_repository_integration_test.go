// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

//go:build integration

package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
)

func TestUserRepository_UpsertByLFID_EmailInUse(t *testing.T) {
	pool := integrationPool(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, email) VALUES (gen_random_uuid(), 'legacy.inuse@example.org')`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE email LIKE '%.inuse@example.org'`)
	})
	lfid, email := "inuse_lfid", "legacy.inuse@example.org"
	if _, err := NewUserRepository(pool).UpsertByLFID(ctx, models.UserCreateInput{LFID: &lfid, Email: &email}); !errors.Is(err, domain.ErrEmailInUse) {
		t.Fatalf("UpsertByLFID err = %v; want ErrEmailInUse", err)
	}
}

// An imported row without an LFID that still holds the verified token email gives it up like any
// other stale holder, so it cannot block the owner's sign-in.
func TestUserRepository_BootstrapByLFID_ReleasesEmailFromImportedRow(t *testing.T) {
	pool := integrationPool(t)
	ctx := context.Background()
	const imported = "00000000-0000-0000-0000-0000000000b1"
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, email) VALUES ($1, 'imported.release@example.org')`, imported); err != nil {
		t.Fatal(err)
	}
	lfid, email := "imported_owner", "imported.release@example.org"
	u, err := NewUserRepository(pool).BootstrapByLFID(ctx, models.UserCreateInput{LFID: &lfid, Email: &email})
	if err != nil {
		t.Fatal(err)
	}
	if u.ID == imported || u.Email == nil || *u.Email != email {
		t.Fatalf("user = %+v; want a new row with email %q", u, email)
	}
	var importedEmail *string
	if err := pool.QueryRow(ctx, `SELECT email FROM users WHERE id = $1`, imported).Scan(&importedEmail); err != nil {
		t.Fatal(err)
	}
	if importedEmail != nil {
		t.Fatalf("imported row email = %q; want NULL", *importedEmail)
	}
}

// Several first sign-ins for one LFID arrive together (Self Serve sends two PUT /v1/me on a third
// of first visits). All find no row; without serialisation the later inserts fail on
// users_email_key before the lfid arbiter applies. Without the per-LFID lock this fails in more
// than half of the iterations. Half the callers spell the LFID in capitals, which the lock and the
// arbiter must treat as the same LFID.
func TestUserRepository_BootstrapByLFID_ConcurrentFirstSignIns(t *testing.T) {
	pool := integrationPool(t)
	ctx := context.Background()
	repo := NewUserRepository(pool)
	for i := 0; i < 100; i++ {
		lfid, email := fmt.Sprintf("race_%d", i), fmt.Sprintf("race_%d@example.org", i)
		const callers = 4
		var wg sync.WaitGroup
		errs := make(chan error, callers)
		for c := 0; c < callers; c++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				spelling := lfid
				if c%2 == 1 {
					spelling = strings.ToUpper(lfid)
				}
				_, err := repo.BootstrapByLFID(ctx, models.UserCreateInput{LFID: &spelling, Email: &email})
				errs <- err
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("iteration %d: %v", i, err)
			}
		}
		var rows int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM users WHERE lower(lfid) = $1 OR email = $2`, lfid, email).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		if rows != 1 {
			t.Fatalf("iteration %d: rows for the LFID or email = %d; want 1", i, rows)
		}
	}
}

// An LFID in another letter case is the same user (#499): the lookup finds the stored row, and the
// upserts write to it without taking its email away as another account's. An invite keeps the
// stored spelling; a sign-in, whose LFID is the verified username, stores its own.
func TestUserRepository_LFIDIgnoresLetterCase(t *testing.T) {
	pool := integrationPool(t)
	ctx := context.Background()
	repo := NewUserRepository(pool)
	stored, email := "JaneDoe", "jane.case@example.org"
	created, err := repo.BootstrapByLFID(ctx, models.UserCreateInput{LFID: &stored, Email: &email})
	if err != nil {
		t.Fatal(err)
	}

	found, err := repo.GetByLFID(ctx, "janedoe")
	if err != nil || found.ID != created.ID {
		t.Fatalf("GetByLFID(janedoe) = %+v, %v; want the JaneDoe row %s", found, err, created.ID)
	}
	name, lower, upper := "Jane Doe", "janedoe", "JANEDOE"
	for _, tc := range []struct {
		label    string
		write    func() (*models.User, error)
		wantLFID string
	}{
		{"invite keeps the stored spelling", func() (*models.User, error) {
			return repo.UpsertByLFID(ctx, models.UserCreateInput{LFID: &upper, Name: &name})
		}, stored},
		{"bootstrap stores the sign-in's spelling", func() (*models.User, error) {
			return repo.BootstrapByLFID(ctx, models.UserCreateInput{LFID: &lower, Email: &email})
		}, lower},
		// Sign-in with a directory email: read the row in one case, write it in another.
		{"if unchanged stores the sign-in's spelling", func() (*models.User, error) {
			read, err := repo.GetByLFID(ctx, upper)
			if err != nil {
				return nil, err
			}
			return repo.UpsertByLFIDIfUnchanged(ctx, models.UserCreateInput{LFID: &stored, Email: &email}, &read.UpdatedOn)
		}, stored},
	} {
		u, err := tc.write()
		if err != nil {
			t.Fatalf("%s: %v", tc.label, err)
		}
		if u.ID != created.ID || u.LFID == nil || *u.LFID != tc.wantLFID || u.Email == nil || *u.Email != email {
			t.Errorf("%s: user = %+v; want row %s with lfid %q and email %q", tc.label, u, created.ID, tc.wantLFID, email)
		}
	}
	// With an access grant, FGA tuples name the stored spelling, so a sign-in in another case keeps it.
	if _, err := pool.Exec(ctx, `INSERT INTO mentorship_approver_team_members (user_id) VALUES ($1)`, created.ID); err != nil {
		t.Fatal(err)
	}
	if u, err := repo.BootstrapByLFID(ctx, models.UserCreateInput{LFID: &upper, Email: &email}); err != nil || u.LFID == nil || *u.LFID != stored {
		t.Fatalf("bootstrap with a grant = %+v, %v; want lfid %q kept", u, err, stored)
	}

	var rows int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM users WHERE lower(lfid) = 'janedoe'`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("rows for janedoe in any case = %d; want 1", rows)
	}

	_, err = pool.Exec(ctx, `INSERT INTO users (id, lfid) VALUES (gen_random_uuid(), 'JANEDOE')`)
	if pgErr := (*pgconn.PgError)(nil); !errors.As(err, &pgErr) || pgErr.ConstraintName != "users_lfid_lower_key" {
		t.Fatalf("insert JANEDOE: err = %v; want a users_lfid_lower_key violation", err)
	}
}

// A verified email held by another LF account's row is stale: bootstrap takes it over and
// clears it there, so a squatted address cannot block the owner's first sign-in.
func TestUserRepository_BootstrapByLFID_ReleasesEmailFromAnotherAccount(t *testing.T) {
	pool := integrationPool(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, email, lfid) VALUES (gen_random_uuid(), 'owner.release@example.org', 'squatter_lfid')`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE lfid IN ('squatter_lfid', 'owner_lfid')`)
	})
	lfid, email := "owner_lfid", "owner.release@example.org"
	u, err := NewUserRepository(pool).BootstrapByLFID(ctx, models.UserCreateInput{LFID: &lfid, Email: &email})
	if err != nil {
		t.Fatal(err)
	}
	if u.Email == nil || *u.Email != email {
		t.Fatalf("email = %v; want %q", u.Email, email)
	}
	var squatter *string
	if err := pool.QueryRow(ctx, `SELECT email FROM users WHERE lfid = 'squatter_lfid'`).Scan(&squatter); err != nil {
		t.Fatal(err)
	}
	if squatter != nil {
		t.Fatalf("squatter email = %q; want NULL", *squatter)
	}
}

// A sign-in with no verified email keeps the stored one, as UpsertByLFID does: clearing it would
// cut the user off from notifications and email invites.
func TestUserRepository_BootstrapByLFID_KeepsEmailWithoutClaim(t *testing.T) {
	pool := integrationPool(t)
	ctx := context.Background()
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE lfid IN ('noclaim_upsert', 'noclaim_bootstrap')`)
	})
	repo := NewUserRepository(pool)
	for lfid, upsert := range map[string]func(context.Context, models.UserCreateInput) (*models.User, error){
		"noclaim_upsert":    repo.UpsertByLFID,
		"noclaim_bootstrap": repo.BootstrapByLFID,
	} {
		stored := lfid + ".stored@example.org"
		if _, err := pool.Exec(ctx, `INSERT INTO users (id, email, lfid) VALUES (gen_random_uuid(), $1, $2)`, stored, lfid); err != nil {
			t.Fatal(err)
		}
		u, err := upsert(ctx, models.UserCreateInput{LFID: &lfid})
		if err != nil {
			t.Fatalf("%s: %v", lfid, err)
		}
		if u.Email == nil || *u.Email != stored {
			t.Fatalf("%s: email = %v; want the stored %q", lfid, u.Email, stored)
		}
	}
}

// Login refreshes the avatar from the identity's picture, and a login without one keeps it.
func TestUserRepository_UpsertByLFID_RefreshesAvatar(t *testing.T) {
	pool := integrationPool(t)
	ctx := context.Background()
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE lfid = 'avatar_lfid'`)
	})
	repo := NewUserRepository(pool)
	lfid, first, second := "avatar_lfid", "https://auth0.example/first.png", "https://auth0.example/second.png"
	for _, tc := range []struct {
		name   string
		avatar *string
		want   string
	}{
		{"first login", &first, first},
		{"new picture", &second, second},
		{"no picture", nil, second},
	} {
		u, err := repo.UpsertByLFID(ctx, models.UserCreateInput{LFID: &lfid, AvatarURL: tc.avatar})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if u.AvatarURL == nil || *u.AvatarURL != tc.want {
			t.Fatalf("%s: avatar_url = %v; want %q", tc.name, u.AvatarURL, tc.want)
		}
	}
}

func TestUserRepository_SearchCandidates(t *testing.T) {
	pool := integrationPool(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
		INSERT INTO users (id, email, lfid, name) VALUES
			(gen_random_uuid(), 'grace.cand@example.org', 'cand_grace', 'Grace Hopper'),
			(gen_random_uuid(), 'gracie.cand@example.org', 'candxgracie', 'Gracie Other'),
			(gen_random_uuid(), 'fan.cand@example.org', 'candxgracie2', 'Aaron Fan'),
			(gen_random_uuid(), 'nolfid.cand@example.org', NULL, 'Grace Nolfid')`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE email LIKE '%.cand@example.org'`)
	})
	repo := NewUserRepository(pool)

	for name, tc := range map[string]struct {
		query string
		want  []string
	}{
		"name substring":         {"hopper", []string{"cand_grace"}},
		"lfid prefix":            {"cand", []string{"candxgracie2", "cand_grace", "candxgracie"}},
		"underscore is literal":  {"cand_", []string{"cand_grace"}},
		"whole email no match":   {"GRACE.cand@example.org", nil},
		"partial email no match": {"cand@example.org", nil},
		"rows without lfid omit": {"nolfid", nil},
		// candxgracie2 sorts first by name, so only the exact-LFID ranking puts candxgracie ahead.
		"exact lfid ranked first": {"candxgracie", []string{"candxgracie", "candxgracie2"}},
	} {
		got, err := repo.SearchCandidates(ctx, tc.query, 10)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var lfids []string
		for _, u := range got {
			lfids = append(lfids, *u.LFID)
		}
		if len(lfids) != len(tc.want) {
			t.Errorf("%s: got %v; want %v", name, lfids, tc.want)
			continue
		}
		for i := range lfids {
			if lfids[i] != tc.want[i] {
				t.Errorf("%s: got %v; want %v", name, lfids, tc.want)
				break
			}
		}
	}
}

// Two accounts holding each other's address bootstrap at once: the row locks are taken in a
// fixed order, so neither sign-in fails with a deadlock and each ends with its own address.
func TestUserRepository_BootstrapByLFID_SwappedAddressesConcurrently(t *testing.T) {
	pool := integrationPool(t)
	ctx := context.Background()
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE lfid IN ('swap_a', 'swap_b')`)
	})
	repo := NewUserRepository(pool)
	accounts := map[string]string{"swap_a": "a.swap@example.org", "swap_b": "b.swap@example.org"}
	for i := 0; i < 20; i++ {
		if _, err := pool.Exec(ctx, `DELETE FROM users WHERE lfid IN ('swap_a', 'swap_b')`); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO users (id, email, lfid) VALUES
			(gen_random_uuid(), 'b.swap@example.org', 'swap_a'),
			(gen_random_uuid(), 'a.swap@example.org', 'swap_b')`); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		errs := make(chan error, len(accounts))
		for lfid, email := range accounts {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := repo.BootstrapByLFID(ctx, models.UserCreateInput{LFID: &lfid, Email: &email})
				errs <- err
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("iteration %d: %v", i, err)
			}
		}
		for lfid, email := range accounts {
			var got *string
			if err := pool.QueryRow(ctx, `SELECT email FROM users WHERE lfid = $1`, lfid).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got == nil || *got != email {
				t.Fatalf("iteration %d: %s email = %v; want %q", i, lfid, got, email)
			}
		}
	}
}

// UpsertByLFIDIfUnchanged writes an email that was looked up before the transaction only while
// the row has not been written since it was read, so a stale directory answer never replaces a
// verified email a concurrent sign-in stored meanwhile. It never takes the address from another row.
func TestUserRepository_UpsertByLFIDIfUnchanged(t *testing.T) {
	pool := integrationPool(t)
	ctx := context.Background()
	repo := NewUserRepository(pool)
	str := func(v string) *string { return &v }
	// seed inserts a row and returns its updated_on as a sign-in reads it before the lookup.
	seed := func(t *testing.T, lfid, email string) *time.Time {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO users (id, email, lfid) VALUES (gen_random_uuid(), $1, $2)`, email, lfid); err != nil {
			t.Fatal(err)
		}
		u, err := repo.GetByLFID(ctx, lfid)
		if err != nil {
			t.Fatal(err)
		}
		return &u.UpdatedOn
	}
	emailOf := func(t *testing.T, lfid string) string {
		t.Helper()
		var email *string
		if err := pool.QueryRow(ctx, `SELECT email FROM users WHERE lfid = $1`, lfid).Scan(&email); err != nil {
			t.Fatal(err)
		}
		if email == nil {
			return "NULL"
		}
		return *email
	}
	// write is the guarded write of a directory address, and asserts what the row holds after it.
	write := func(t *testing.T, lfid string, updatedOn *time.Time, want string) {
		t.Helper()
		if _, err := repo.UpsertByLFIDIfUnchanged(ctx, models.UserCreateInput{LFID: &lfid, Email: str(lfid + ".dir@example.org")}, updatedOn); err != nil {
			t.Fatal(err)
		}
		if got := emailOf(t, lfid); got != want {
			t.Fatalf("stored email = %s; want %s", got, want)
		}
	}

	t.Run("row not written since the read: email replaced", func(t *testing.T) {
		updatedOn := seed(t, "guard_same", "guard_same.old@example.org")
		write(t, "guard_same", updatedOn, "guard_same.dir@example.org")
	})

	// The token sign-in that lands during the lookup stores a new address, or confirms the one
	// already stored: either way the row was written, and the directory's answer is not.
	for lfid, verified := range map[string]string{
		"guard_newer":     "guard_newer.verified@example.org",
		"guard_confirmed": "guard_confirmed.old@example.org",
	} {
		t.Run(lfid+": email a token sign-in stored since the read is kept", func(t *testing.T) {
			updatedOn := seed(t, lfid, lfid+".old@example.org")
			if _, err := repo.BootstrapByLFID(ctx, models.UserCreateInput{LFID: &lfid, Email: &verified}); err != nil {
				t.Fatal(err)
			}
			write(t, lfid, updatedOn, verified)
		})
	}

	t.Run("row created since the read: its email is kept", func(t *testing.T) {
		seed(t, "guard_created", "guard_created.verified@example.org")
		write(t, "guard_created", nil, "guard_created.verified@example.org")
	})

	t.Run("no row: created with the email", func(t *testing.T) {
		write(t, "guard_new", nil, "guard_new.dir@example.org")
	})

	t.Run("an address another row holds is refused and both rows keep their email", func(t *testing.T) {
		seed(t, "guard_holder", "guard_holder@example.org")
		updatedOn := seed(t, "guard_caller", "guard_caller@example.org")
		lfid := "guard_caller"
		_, err := repo.UpsertByLFIDIfUnchanged(ctx, models.UserCreateInput{LFID: &lfid, Email: str("guard_holder@example.org")}, updatedOn)
		if !errors.Is(err, domain.ErrEmailInUse) {
			t.Fatalf("err = %v; want ErrEmailInUse", err)
		}
		if holder, caller := emailOf(t, "guard_holder"), emailOf(t, lfid); holder != "guard_holder@example.org" || caller != "guard_caller@example.org" {
			t.Fatalf("holder email = %s, caller email = %s; want both unchanged", holder, caller)
		}
	})
}

// A grant written for a user while their sign-in in another letter case runs is seen by the
// sign-in's grant check, so the spelling the grant's FGA tuple names is kept. The sign-in carries no
// email, the path that took no row lock before the upsert.
func TestUserRepository_BootstrapByLFID_KeepsSpellingForAConcurrentGrant(t *testing.T) {
	pool := integrationPool(t)
	ctx := context.Background()
	repo := NewUserRepository(pool)
	stored, signedIn := "GrantRace", "grantrace"
	user, err := repo.UpsertByLFID(ctx, models.UserCreateInput{LFID: &stored})
	if err != nil {
		t.Fatal(err)
	}

	// The grant, stopped before it commits; its foreign key holds a key-share lock on the user row.
	grant, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = grant.Rollback(ctx) }()
	if _, err := grant.Exec(ctx, `INSERT INTO mentorship_approver_team_members (user_id) VALUES ($1)`, user.ID); err != nil {
		t.Fatal(err)
	}

	signIn := make(chan *models.User, 1)
	go func() {
		u, err := repo.BootstrapByLFID(ctx, models.UserCreateInput{LFID: &signedIn})
		if err != nil {
			t.Errorf("sign-in: %v", err)
		}
		signIn <- u
	}()

	// Commit the grant only once the sign-in is waiting on it.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var waiting int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_locks WHERE NOT granted`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the sign-in never waited on the uncommitted grant")
		}
	}
	if err := grant.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if u := <-signIn; u == nil || u.LFID == nil || *u.LFID != stored {
		t.Fatalf("sign-in = %+v; want lfid %q kept for the grant", u, stored)
	}
}

// A write that stores an address for the first time leaves no row for a later claim to lock.
// A verified sign-in for the same address waits for that write to finish and then takes the
// address back, instead of finding no holder to release and failing on the unique email.
func TestUserRepository_BootstrapByLFID_WaitsForAnUncommittedClaim(t *testing.T) {
	pool := integrationPool(t)
	ctx := context.Background()
	email := "claim.race@example.org"

	// Another account's directory write of the address, stopped before it commits.
	claim, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = claim.Rollback(ctx) }()
	if _, err := claim.Exec(ctx, lockUserEmail, email); err != nil {
		t.Fatal(err)
	}
	if _, err := claim.Exec(ctx, `INSERT INTO users (id, email, lfid) VALUES (gen_random_uuid(), $1, 'claim_directory')`, email); err != nil {
		t.Fatal(err)
	}

	lfid := "claim_verified"
	signIn := make(chan error, 1)
	go func() {
		_, err := NewUserRepository(pool).BootstrapByLFID(ctx, models.UserCreateInput{LFID: &lfid, Email: &email})
		signIn <- err
	}()

	// Commit the claim only once the sign-in is waiting on it.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var waiting int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_locks WHERE NOT granted`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the verified sign-in never waited on the uncommitted claim")
		}
	}
	if err := claim.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-signIn; err != nil {
		t.Fatalf("verified sign-in: %v", err)
	}

	var verified, directory *string
	if err := pool.QueryRow(ctx, `SELECT
		(SELECT email FROM users WHERE lfid = 'claim_verified'),
		(SELECT email FROM users WHERE lfid = 'claim_directory')`).Scan(&verified, &directory); err != nil {
		t.Fatal(err)
	}
	if verified == nil || *verified != email || directory != nil {
		t.Fatalf("verified email = %v, directory claimant email = %v; want the address moved to the verified account", verified, directory)
	}
}
