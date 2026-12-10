// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package service_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/service"
)

type stubDirectory struct {
	usernames map[string]string
	accounts  map[string]*models.LFAccount
	emails    map[string]string
	err       error
	calls     atomic.Int32
}

func (d *stubDirectory) UsernameByEmail(_ context.Context, email string) (string, error) {
	d.calls.Add(1)
	if d.err != nil {
		return "", d.err
	}
	if u, ok := d.usernames[email]; ok {
		return u, nil
	}
	return "", domain.ErrAccountNotFound
}

func (d *stubDirectory) Account(_ context.Context, username string) (*models.LFAccount, error) {
	d.calls.Add(1)
	if d.err != nil {
		return nil, d.err
	}
	if a, ok := d.accounts[username]; ok {
		return a, nil
	}
	return nil, domain.ErrAccountNotFound
}

func (d *stubDirectory) PrimaryEmail(_ context.Context, username string) (string, error) {
	d.calls.Add(1)
	if d.err != nil {
		return "", d.err
	}
	if e, ok := d.emails[username]; ok {
		return e, nil
	}
	return "", domain.ErrAccountNotFound
}

type stubInviteeUsers struct {
	stubLFIDUsers
	upserted  *models.UserCreateInput
	upsertErr error
	found     []*models.User
}

func (s *stubInviteeUsers) UpsertByLFID(_ context.Context, in models.UserCreateInput) (*models.User, error) {
	if s.upsertErr != nil {
		return nil, s.upsertErr
	}
	s.upserted = &in
	id := "new-user"
	if existing, ok := s.ids[*in.LFID]; ok {
		id = existing
	}
	return &models.User{ID: id, LFID: in.LFID, Email: in.Email}, nil
}

func (s *stubInviteeUsers) SearchCandidates(context.Context, string, int) ([]*models.User, error) {
	return s.found, nil
}

func newDirectory() *stubDirectory {
	ada := &models.LFAccount{Username: "ada", Name: ptr("Ada Lovelace"), AvatarURL: ptr("https://example.org/ada.png")}
	return &stubDirectory{
		usernames: map[string]string{"ada@example.org": "ada", "ada.primary@example.org": "ada", "mentor@example.org": "mentor-lfid"},
		accounts:  map[string]*models.LFAccount{"ada": ada},
		emails:    map[string]string{"ada": "ada.primary@example.org", "mentor-lfid": "mentor@example.org"},
	}
}

func newInviteSvc(users *stubInviteeUsers, dir domain.AccountDirectory, memberRepo *stubMemberRepo, n *stubNotifier) *service.ProgramMemberService {
	users.ids = map[string]string{"mentor-lfid": "mentor-1", "legacy+user": "legacy-1"}
	users.emails = map[string]string{"mentor-lfid": "mentor@example.org", "legacy+user": "legacy@example.org"}
	return service.NewProgramMemberService(asActingAdmin(memberRepo), publishedProgRepo(), users, dir, n, "test-secret")
}

// asActingAdmin makes every caller an active Program Admin of the program, unless
// the test stubs that lookup itself.
func asActingAdmin(memberRepo *stubMemberRepo) *stubMemberRepo {
	if memberRepo.findActiveAdmin == nil {
		memberRepo.findActiveAdmin = func(_ context.Context, programID, userID string) (*models.ProgramMember, error) {
			return &models.ProgramMember{ProgramID: programID, UserID: userID, MemberType: models.MemberTypeProgramAdmin, Status: memberStatus(models.ProgramMemberStatusApproved)}, nil
		}
	}
	return memberRepo
}

func capturingMemberRepo(captured *models.ProgramMemberCreateInput) *stubMemberRepo {
	return &stubMemberRepo{
		create: func(_ context.Context, _ string, in models.ProgramMemberCreateInput) (*models.ProgramMember, error) {
			*captured = in
			return &models.ProgramMember{UserID: in.UserID, Status: in.Status}, nil
		},
	}
}

func TestProgramMemberService_Create_CreatesUserForNewLFAccount(t *testing.T) {
	for name, input := range map[string]models.ProgramMemberCreateInput{
		"by lfid":  {LFID: "ada", MemberType: models.MemberTypeMentor},
		"by email": {Email: ptr(" ada@example.org "), MemberType: models.MemberTypeMentor},
	} {
		var captured models.ProgramMemberCreateInput
		users := &stubInviteeUsers{}
		n := &stubNotifier{}
		_, err := createAsAdmin(newInviteSvc(users, newDirectory(), capturingMemberRepo(&captured), n), input)
		if err != nil {
			t.Fatalf("%s: Create: %v", name, err)
		}
		if users.upserted == nil || *users.upserted.LFID != "ada" || *users.upserted.Email != "ada.primary@example.org" || *users.upserted.Name != "Ada Lovelace" {
			t.Errorf("%s: upserted = %+v; want ada with her primary email and name", name, users.upserted)
		}
		if captured.UserID != "new-user" {
			t.Errorf("%s: user_id = %q; want new-user", name, captured.UserID)
		}
		if n.mentorInvitedCalls != 1 {
			t.Errorf("%s: NotifyMentorInvited called %d times; want 1", name, n.mentorInvitedCalls)
		}
	}
}

func TestProgramMemberService_Create_ExistingUserKeepsStoredEmail(t *testing.T) {
	for name, tc := range map[string]struct {
		input     models.ProgramMemberCreateInput
		dir       *stubDirectory
		noDir     bool
		wantCalls int32
	}{
		"by lfid, auth-service down": {input: models.ProgramMemberCreateInput{LFID: "mentor-lfid"}, dir: &stubDirectory{err: domain.ErrUpstreamUnavailable}},
		"by lfid in another case":    {input: models.ProgramMemberCreateInput{LFID: "Mentor-LFID"}, dir: &stubDirectory{err: domain.ErrUpstreamUnavailable}},
		"by email, address changed":  {input: models.ProgramMemberCreateInput{Email: ptr("mentor@example.org")}, dir: &stubDirectory{usernames: map[string]string{"mentor@example.org": "mentor-lfid"}, emails: map[string]string{"mentor-lfid": "new@example.org"}}, wantCalls: 1},
		"legacy lfid":                {input: models.ProgramMemberCreateInput{LFID: "legacy+user"}, dir: &stubDirectory{err: domain.ErrUpstreamUnavailable}},
		"no directory":               {input: models.ProgramMemberCreateInput{LFID: "mentor-lfid"}, dir: &stubDirectory{}, noDir: true},
	} {
		tc.input.MemberType = models.MemberTypeMentor
		var captured models.ProgramMemberCreateInput
		users := &stubInviteeUsers{}
		var d domain.AccountDirectory = tc.dir
		if tc.noDir {
			d = nil
		}
		_, err := createAsAdmin(newInviteSvc(users, d, capturingMemberRepo(&captured), &stubNotifier{}), tc.input)
		if err != nil || captured.UserID == "" || users.upserted != nil || tc.dir.calls.Load() != tc.wantCalls {
			t.Errorf("%s: err = %v, user_id = %q, upserted = %v, calls = %d; want the local user, no write and %d auth-service calls",
				name, err, captured.UserID, users.upserted, tc.dir.calls.Load(), tc.wantCalls)
		}
	}
}

func TestProgramMemberService_Create_ExistingUserWithoutEmailGetsPrimaryEmail(t *testing.T) {
	for name, tc := range map[string]struct {
		input  models.ProgramMemberCreateInput
		stored map[string]string
	}{
		"missing, by lfid": {input: models.ProgramMemberCreateInput{LFID: "mentor-lfid"}, stored: map[string]string{}},
		// auth-service is asked for, and the upsert keeps, the stored spelling.
		"missing, by lfid in another case": {input: models.ProgramMemberCreateInput{LFID: "MENTOR-LFID"}, stored: map[string]string{}},
		"missing, by email":                {input: models.ProgramMemberCreateInput{Email: ptr("mentor@example.org")}, stored: map[string]string{}},
		"blank, by lfid":                   {input: models.ProgramMemberCreateInput{LFID: "mentor-lfid"}, stored: map[string]string{"mentor-lfid": "  "}},
		"blank, by email":                  {input: models.ProgramMemberCreateInput{Email: ptr("mentor@example.org")}, stored: map[string]string{"mentor-lfid": ""}},
	} {
		tc.input.MemberType = models.MemberTypeMentor
		var captured models.ProgramMemberCreateInput
		users := &stubInviteeUsers{}
		svc := newInviteSvc(users, newDirectory(), capturingMemberRepo(&captured), &stubNotifier{})
		users.emails = tc.stored
		_, err := createAsAdmin(svc, tc.input)
		if err != nil || captured.UserID != "mentor-1" {
			t.Errorf("%s: err = %v, user_id = %q; want existing mentor-1", name, err, captured.UserID)
			continue
		}
		if users.upserted == nil || *users.upserted.LFID != "mentor-lfid" || *users.upserted.Email != "mentor@example.org" || users.upserted.Name != nil {
			t.Errorf("%s: upserted = %+v; want only the primary email stored", name, users.upserted)
		}
	}
}

// A legacy row may store a spelling the LF account does not have: auth-service, which matches
// case-sensitively, misses the stored spelling and is asked again for the requested one. The
// stored spelling is kept.
func TestProgramMemberService_Create_ExistingUserStoredInAnotherCase(t *testing.T) {
	for name, input := range map[string]models.ProgramMemberCreateInput{
		"by lfid":  {LFID: "Mentor-LFID"},
		"by email": {Email: ptr("mentor@example.org")},
	} {
		input.MemberType = models.MemberTypeMentor
		var captured models.ProgramMemberCreateInput
		users := &stubInviteeUsers{}
		dir := &stubDirectory{
			usernames: map[string]string{"mentor@example.org": "Mentor-LFID"},
			emails:    map[string]string{"Mentor-LFID": "mentor@example.org"},
		}
		svc := newInviteSvc(users, dir, capturingMemberRepo(&captured), &stubNotifier{})
		users.emails = map[string]string{}
		if _, err := createAsAdmin(svc, input); err != nil || captured.UserID != "mentor-1" {
			t.Errorf("%s: err = %v, user_id = %q; want existing mentor-1", name, err, captured.UserID)
			continue
		}
		if users.upserted == nil || *users.upserted.LFID != "mentor-lfid" || users.upserted.Email == nil || *users.upserted.Email != "mentor@example.org" {
			t.Errorf("%s: upserted = %+v; want the stored spelling with the account's primary email", name, users.upserted)
		}
	}
}

func TestProgramMemberService_Create_ExistingUserWithoutEmailLookupErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		dir       *stubDirectory
		upsertErr error
		want      error
	}{
		"directory down":       {dir: &stubDirectory{err: domain.ErrUpstreamUnavailable}, want: domain.ErrUpstreamUnavailable},
		"account gone":         {dir: &stubDirectory{}, want: domain.ErrIneligible},
		"primary email in use": {dir: &stubDirectory{emails: map[string]string{"mentor-lfid": "taken@example.org"}}, upsertErr: domain.ErrEmailInUse, want: domain.ErrIneligible},
	} {
		created := false
		memberRepo := &stubMemberRepo{create: func(context.Context, string, models.ProgramMemberCreateInput) (*models.ProgramMember, error) {
			created = true
			return &models.ProgramMember{}, nil
		}}
		users := &stubInviteeUsers{upsertErr: tc.upsertErr}
		svc := newInviteSvc(users, tc.dir, memberRepo, &stubNotifier{})
		users.emails = map[string]string{}
		_, err := createAsAdmin(svc, models.ProgramMemberCreateInput{LFID: "mentor-lfid", MemberType: models.MemberTypeMentor})
		if !errors.Is(err, tc.want) || created {
			t.Errorf("%s: err = %v, created = %v; want %v and no member", name, err, created, tc.want)
		}
	}
}

func TestProgramMemberService_Create_PrimaryEmailHeldByAnotherUser(t *testing.T) {
	created := false
	memberRepo := &stubMemberRepo{create: func(context.Context, string, models.ProgramMemberCreateInput) (*models.ProgramMember, error) {
		created = true
		return &models.ProgramMember{}, nil
	}}
	users := &stubInviteeUsers{upsertErr: domain.ErrEmailInUse}
	_, err := createAsAdmin(newInviteSvc(users, newDirectory(), memberRepo, &stubNotifier{}),
		models.ProgramMemberCreateInput{LFID: "ada", MemberType: models.MemberTypeMentor})
	if !errors.Is(err, domain.ErrIneligible) || created {
		t.Errorf("err = %v, created = %v; want ErrIneligible and no member", err, created)
	}
}

func TestProgramMemberService_Create_InviteeErrors(t *testing.T) {
	badStatus := models.ProgramMemberStatus("bogus")
	for name, tc := range map[string]struct {
		input     models.ProgramMemberCreateInput
		directory *stubDirectory
		noDir     bool
		want      error
	}{
		"unknown lfid":             {input: models.ProgramMemberCreateInput{LFID: "nobody"}, directory: newDirectory(), want: domain.ErrIneligible},
		"lfid in another casing":   {input: models.ProgramMemberCreateInput{LFID: "Ada"}, directory: newDirectory(), want: domain.ErrIneligible},
		"invalid email":            {input: models.ProgramMemberCreateInput{Email: ptr("not an email")}, directory: newDirectory(), want: domain.ErrInvalidInput},
		"uuid lfid":                {input: models.ProgramMemberCreateInput{LFID: "4f9c1f4e-7d0a-4c43-9d0e-1b2f3c4d5e6f"}, directory: newDirectory(), want: domain.ErrInvalidInput},
		"authelia token lfid":      {input: models.ProgramMemberCreateInput{LFID: "authelia_at_abc123"}, directory: newDirectory(), want: domain.ErrInvalidInput},
		"directory down":           {input: models.ProgramMemberCreateInput{LFID: "ada"}, directory: &stubDirectory{err: domain.ErrUpstreamUnavailable}, want: domain.ErrUpstreamUnavailable},
		"email without dir":        {input: models.ProgramMemberCreateInput{Email: ptr("ada@example.org")}, noDir: true, want: domain.ErrUpstreamUnavailable},
		"lfid without dir":         {input: models.ProgramMemberCreateInput{LFID: "ada"}, noDir: true, want: domain.ErrIneligible},
		"nothing identifies":       {input: models.ProgramMemberCreateInput{Email: ptr("  ")}, directory: newDirectory(), want: domain.ErrInvalidInput},
		"invalid status, new lfid": {input: models.ProgramMemberCreateInput{LFID: "ada", Status: &badStatus}, directory: newDirectory(), want: domain.ErrInvalidInput},
		"invalid status, email":    {input: models.ProgramMemberCreateInput{Email: ptr("mentor@example.org"), Status: &badStatus}, directory: newDirectory(), want: domain.ErrInvalidInput},
	} {
		tc.input.MemberType = models.MemberTypeMentor
		created := false
		memberRepo := &stubMemberRepo{
			create: func(context.Context, string, models.ProgramMemberCreateInput) (*models.ProgramMember, error) {
				created = true
				return &models.ProgramMember{}, nil
			},
		}
		var dir domain.AccountDirectory
		if !tc.noDir {
			dir = tc.directory
		}
		users := &stubInviteeUsers{}
		_, err := createAsAdmin(newInviteSvc(users, dir, memberRepo, &stubNotifier{}), tc.input)
		if !errors.Is(err, tc.want) || created || users.upserted != nil {
			t.Errorf("%s: err = %v, created = %v, upserted = %v; want %v and no writes", name, err, created, users.upserted != nil, tc.want)
		}
		if (name == "uuid lfid" || name == "authelia token lfid" || strings.HasPrefix(name, "invalid status")) && tc.directory.calls.Load() != 0 {
			t.Errorf("%s reached auth-service %d times", name, tc.directory.calls.Load())
		}
	}
}

func TestProgramMemberService_SearchCandidates(t *testing.T) {
	local := &models.User{LFID: ptr("ada-local"), Name: ptr("Ada Local"), Email: ptr("ada.local@example.org")}
	search := func(users *stubInviteeUsers, dir domain.AccountDirectory, query string) ([]*models.MentorCandidate, error) {
		return newInviteSvc(users, dir, &stubMemberRepo{}, &stubNotifier{}).SearchCandidates(context.Background(), "prog-1", query)
	}

	t.Run("short query", func(t *testing.T) {
		_, err := search(&stubInviteeUsers{}, newDirectory(), " a ")
		if !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("err = %v; want ErrInvalidInput", err)
		}
	})

	t.Run("unpublished program", func(t *testing.T) {
		progRepo := &stubProgRepo{getByID: func(_ context.Context, id string) (*models.Program, error) {
			return &models.Program{ID: id, Status: models.ProgramStatusPending}, nil
		}}
		dir := newDirectory()
		_, err := service.NewProgramMemberService(&stubMemberRepo{}, progRepo, &stubInviteeUsers{}, dir, &stubNotifier{}, "").
			SearchCandidates(context.Background(), "prog-1", "ada@example.org")
		if !errors.Is(err, domain.ErrInvalidInput) || dir.calls.Load() != 0 {
			t.Fatalf("err = %v, calls = %d; want ErrInvalidInput and no auth-service call", err, dir.calls.Load())
		}
	})

	t.Run("email resolves only to the account auth-service names", func(t *testing.T) {
		claimed := &models.User{LFID: ptr("impostor"), Name: ptr("Impostor"), Email: ptr("ada@example.org")}
		got, err := search(&stubInviteeUsers{found: []*models.User{claimed, local}}, newDirectory(), "ada@example.org")
		if err != nil || len(got) != 1 || got[0].LFID != "ada" || *got[0].Name != "Ada Lovelace" {
			t.Fatalf("got %v, err %v; want only ada", got, err)
		}
	})

	t.Run("email errors", func(t *testing.T) {
		got, err := search(&stubInviteeUsers{found: []*models.User{local}}, newDirectory(), "ada.local@example.org")
		if err != nil || len(got) != 0 {
			t.Errorf("unknown email: got %v, err %v; want empty", got, err)
		}
		_, err = search(&stubInviteeUsers{found: []*models.User{local}}, nil, "ada.local@example.org")
		if !errors.Is(err, domain.ErrUpstreamUnavailable) {
			t.Errorf("no directory: err = %v; want ErrUpstreamUnavailable", err)
		}
		_, err = search(&stubInviteeUsers{}, &stubDirectory{err: domain.ErrUpstreamUnavailable}, "ada@example.org")
		if !errors.Is(err, domain.ErrUpstreamUnavailable) {
			t.Errorf("directory down: err = %v; want ErrUpstreamUnavailable", err)
		}
	})

	t.Run("authelia token never reaches auth-service", func(t *testing.T) {
		dir := newDirectory()
		got, err := search(&stubInviteeUsers{}, dir, "authelia_at_abc123")
		if err != nil || len(got) != 0 || dir.calls.Load() != 0 {
			t.Fatalf("got %v, err %v, calls %d; want empty and no auth-service call", got, err, dir.calls.Load())
		}
	})

	t.Run("differently cased local LFID still looks up the exact account", func(t *testing.T) {
		lower := &models.User{LFID: ptr("alice"), Name: ptr("Alice Lower")}
		dir := &stubDirectory{accounts: map[string]*models.LFAccount{"Alice": {Username: "Alice", Name: ptr("Alice Upper")}}}
		got, err := search(&stubInviteeUsers{found: []*models.User{lower}}, dir, "Alice")
		if err != nil || len(got) != 2 || got[0].LFID != "Alice" || got[1].LFID != "alice" {
			t.Fatalf("got %v, err %v; want Alice from auth-service, then the local alice", got, err)
		}
	})

	t.Run("name query never reaches auth-service", func(t *testing.T) {
		dir := newDirectory()
		got, err := search(&stubInviteeUsers{found: []*models.User{local}}, dir, "Ada Lo")
		if err != nil || len(got) != 1 || dir.calls.Load() != 0 {
			t.Fatalf("got %v, err %v, calls %d; want local only", got, err, dir.calls.Load())
		}
	})

	t.Run("unknown account returns local results", func(t *testing.T) {
		got, err := search(&stubInviteeUsers{}, newDirectory(), "nobody")
		if err != nil || len(got) != 0 {
			t.Fatalf("got %v, err %v; want empty", got, err)
		}
	})

	t.Run("LF account is kept within the limit", func(t *testing.T) {
		full := make([]*models.User, 10)
		for i := range full {
			full[i] = &models.User{LFID: ptr(fmt.Sprintf("ada-%d", i))}
		}
		got, err := search(&stubInviteeUsers{found: full}, newDirectory(), "ada")
		if err != nil || len(got) != 10 || got[0].LFID != "ada" || got[9].LFID != "ada-8" {
			t.Fatalf("got %d candidates, err %v; want ada then the first nine local matches", len(got), err)
		}
	})

	t.Run("auth-service failure keeps the local results", func(t *testing.T) {
		got, err := search(&stubInviteeUsers{found: []*models.User{local}}, &stubDirectory{err: domain.ErrUpstreamUnavailable}, "grace")
		if err != nil || len(got) != 1 || got[0].LFID != "ada-local" {
			t.Fatalf("got %v, err %v; want the local match", got, err)
		}
	})

	t.Run("auth-service failure without local results", func(t *testing.T) {
		_, err := search(&stubInviteeUsers{}, &stubDirectory{err: domain.ErrUpstreamUnavailable}, "grace")
		if !errors.Is(err, domain.ErrUpstreamUnavailable) {
			t.Fatalf("err = %v; want ErrUpstreamUnavailable rather than an empty list", err)
		}
	})
}
