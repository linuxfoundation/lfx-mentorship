// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package lfxmentorshipbackend_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestRuleSetDoesNotContainRetiredRoutesOrBroadProgramMethods(t *testing.T) {
	contents, err := os.ReadFile("templates/ruleset.yaml")
	if err != nil {
		t.Fatalf("read RuleSet: %v", err)
	}
	ruleset := string(contents)
	for _, retired := range []string{
		"/mentorship/v1/me/:profileType",
		"/mentorship/v1/program-terms/:id",
		"/mentorship/v1/internal/metrics",
		"/mentorship/v1/admin/approver-team/members",
	} {
		if strings.Contains(ruleset, retired) {
			t.Errorf("RuleSet contains retired route %q", retired)
		}
	}
	routeLines := map[string]bool{}
	for _, line := range strings.Split(ruleset, "\n") {
		routeLines[strings.TrimSpace(line)] = true
	}
	for _, profile := range []string{
		"- path: /mentorship/v1/mentors/:id",
		"- path: /mentorship/v1/mentees/:id",
	} {
		if !routeLines[profile] {
			t.Errorf("RuleSet is missing public directory profile route %q", profile)
		}
	}
	resolverStart := strings.Index(ruleset, "id: rule:lfx:lfx-mentorship-backend:public-resolver")
	if resolverStart < 0 {
		t.Fatal("RuleSet is missing the public resolver rule")
	}
	resolverEnd := strings.Index(ruleset[resolverStart:], "\n    - id:")
	if resolverEnd < 0 {
		t.Fatal("RuleSet public resolver rule has no following rule boundary")
	}
	resolverBlock := ruleset[resolverStart : resolverStart+resolverEnd]
	if strings.Count(resolverBlock, "- path:") != 1 || !strings.Contains(resolverBlock, "- path: /mentorship/v1/programs/resolve/:id") {
		t.Fatalf("public resolver rule contains unexpected routes:\n%s", resolverBlock)
	}
	if strings.Contains(ruleset, "methods: [PATCH, POST, DELETE]") {
		t.Fatal("RuleSet contains broad program mutation methods")
	}
	if !strings.Contains(ruleset, "/mentorship/v1/me/profiles/by-id/:id") {
		t.Fatal("RuleSet is missing profile-by-ID coverage")
	}
	for _, required := range []string{
		"object: mentorship_approver_team:global",
		"relation: reviewer",
		"relation: manager",
		"relation: assignee",
		"/mentorship/v1/programs/:programID/terms/:id/applications/bulk-decline",
	} {
		if !strings.Contains(ruleset, required) {
			t.Errorf("RuleSet is missing required authorization mapping %q", required)
		}
	}
}

func TestPublicCatalogRuleIsAnonymousReadOnly(t *testing.T) {
	block := ruleBlock(t, "programs-catalog-public")
	if strings.Count(block, "- path:") != 1 || !strings.Contains(block, "- path: /mentorship/v1/programs/catalog\n") {
		t.Fatalf("public catalog rule must cover only the catalog collection:\n%s", block)
	}
	assertAnonymousReadOnly(t, "public catalog", block)
}

func TestPublicCollectionsRuleIsAnonymousReadOnly(t *testing.T) {
	block := ruleBlock(t, "public-collections")
	paths := []string{
		"/mentorship/v1/programs",
		"/mentorship/v1/mentors",
		"/mentorship/v1/mentors/summary",
		"/mentorship/v1/mentees",
		"/mentorship/v1/mentees/summary",
		"/mentorship/v1/summary",
		"/mentorship/v1/funding-stats/total",
	}
	if got := strings.Count(block, "- path:"); got != len(paths) {
		t.Fatalf("public collections rule has %d routes, want %d:\n%s", got, len(paths), block)
	}
	for _, path := range paths {
		if !strings.Contains(block, "- path: "+path+"\n") {
			t.Errorf("public collections rule is missing %q", path)
		}
	}
	assertAnonymousReadOnly(t, "public collections", block)
}

// ruleBlock returns the RuleSet text of the rule with the given id suffix, up to the next rule.
func ruleBlock(t *testing.T, id string) string {
	t.Helper()
	contents, err := os.ReadFile("templates/ruleset.yaml")
	if err != nil {
		t.Fatalf("read RuleSet: %v", err)
	}
	ruleset := string(contents)
	start := strings.Index(ruleset, "id: rule:lfx:lfx-mentorship-backend:"+id+"\n")
	if start < 0 {
		t.Fatalf("RuleSet is missing rule %q", id)
	}
	end := strings.Index(ruleset[start:], "\n    - id:")
	if end < 0 {
		t.Fatalf("RuleSet rule %q has no following rule boundary", id)
	}
	return ruleset[start : start+end]
}

func assertAnonymousReadOnly(t *testing.T, name, block string) {
	t.Helper()
	if !strings.Contains(block, "methods: [GET]\n") {
		t.Errorf("%s rule must be GET-only", name)
	}
	for _, required := range []string{
		"- authenticator: anonymous_authenticator",
		"- authorizer: allow_all",
		"- finalizer: create_jwt",
	} {
		if !strings.Contains(block, required) {
			t.Errorf("%s rule is missing %q", name, required)
		}
	}
}

func TestFileRoutesUseTheirClassRelation(t *testing.T) {
	for _, tc := range []struct {
		rule, method, path, relation string
	}{
		{"program-logo-delete", "DELETE", "/mentorship/v1/programs/:id/logo", "relation: writer"},
		{"programs-public", "GET", "/mentorship/v1/programs/:id/logo-download", "relation: viewer"},
		{"tasks-file-upload", "POST", "/mentorship/v1/tasks/:id/file-upload", "relation: assignee"},
		{"tasks-file-delete", "DELETE", "/mentorship/v1/tasks/:id/file", "relation: assignee"},
		{"tasks-auditor", "GET", "/mentorship/v1/tasks/:id/file-download", "relation: auditor"},
	} {
		block := ruleBlock(t, tc.rule)
		if !strings.Contains(block, "- path: "+tc.path+"\n") {
			t.Errorf("rule %q is missing %q", tc.rule, tc.path)
		}
		if !strings.Contains(block, tc.method) {
			t.Errorf("rule %q does not allow %s", tc.rule, tc.method)
		}
		if !strings.Contains(block, tc.relation) {
			t.Errorf("rule %q for %q lacks %q", tc.rule, tc.path, tc.relation)
		}
	}
	// No private-class download route may be anonymous.
	if strings.Contains(ruleBlock(t, "tasks-auditor"), "anonymous_authenticator") {
		t.Error("task file download must not be anonymous")
	}
}

// TestProgramLogoUploadRuleFollowsRolloutFlag renders the rule both ways: the
// gateway check stays by default so a RuleSet applied mid-rollout never meets a
// pod that does not check, and only the flag moves the decision to the service.
func TestProgramLogoUploadRuleFollowsRolloutFlag(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm is not installed")
	}
	const fgaCheck = "object: 'mentorship_program:{{- .Request.URL.Captures.id -}}'\n              relation: writer"
	for name, tc := range map[string]struct {
		args          []string
		want, mustNot string
	}{
		"default keeps the gateway check": {want: fgaCheck, mustNot: "allow_all"},
		"flag moves it to the service":    {args: []string{"--set", "heimdall.logoUploadServiceAuthz=true"}, want: "- authorizer: allow_all", mustNot: "openfga_check"},
	} {
		t.Run(name, func(t *testing.T) {
			block := renderedRuleBlock(t, "program-logo-upload", tc.args...)
			if strings.Count(block, "- path:") != 1 || !strings.Contains(block, "- path: /mentorship/v1/programs/:id/logo-upload\n") || !strings.Contains(block, "methods: [POST]\n") {
				t.Fatalf("logo upload rule must cover only POST logo-upload:\n%s", block)
			}
			if !strings.Contains(block, "- authenticator: oidc") || strings.Contains(block, "anonymous_authenticator") {
				t.Errorf("logo upload rule must require an authenticated caller:\n%s", block)
			}
			if !strings.Contains(block, tc.want) || strings.Contains(block, tc.mustNot) {
				t.Errorf("logo upload rule: want %q and no %q:\n%s", tc.want, tc.mustNot, block)
			}
		})
	}
}

// renderedRuleBlock renders the RuleSet through helm and returns the rule with the given id suffix.
func renderedRuleBlock(t *testing.T, id string, extra ...string) string {
	t.Helper()
	rendered := render(t, "templates/ruleset.yaml", extra...)
	start := strings.Index(rendered, "id: rule:lfx:lfx-mentorship-backend:"+id+"\n")
	if start < 0 {
		t.Fatalf("rendered RuleSet is missing rule %q", id)
	}
	end := strings.Index(rendered[start:], "\n    - id:")
	if end < 0 {
		end = len(rendered) - start
	}
	return rendered[start : start+end]
}

// render renders one template through helm with every required value set, plus extra.
func render(t *testing.T, template string, extra ...string) string {
	t.Helper()
	out, err := tryRender(template, extra...)
	if err != nil {
		t.Fatalf("helm template: %v\n%s", err, out)
	}
	return out
}

func tryRender(template string, extra ...string) (string, error) {
	args := []string{"template", "x", ".", "-s", template,
		"--set", "image.tag=t",
		"--set", "secretName=s",
		"--set", "config.HEIMDALL_JWKS_URL=https://h/jwks",
		"--set", "config.HEIMDALL_JWT_AUDIENCE=a",
		"--set", "config.HEIMDALL_JWT_ISSUER=i",
		"--set", "config.AWS_REGION=us-west-2",
		"--set", "config.FGA_NATS_URL=nats://nats:4222",
		"--set", "config.EMAIL_COPY_INBOX=copy@example.org",
		"--set", "config.EMAIL_REVIEW_INBOX=review@example.org",
		"--set", "config.PUBLIC_SITE_URL=https://mentorship.example.org",
		"--set", "config.SELF_SERVE_URL=https://app.example.org",
		"--set", "lfx.domain=example.org",
		"--set", "traefik.gateway.name=gw",
		"--set", "traefik.gateway.namespace=lfx",
		"--set", "heimdall.enabled=true",
		"--set", "heimdall.addMiddleware=true",
		"--set", "heimdall.url=http://heimdall:4456",
		"--set", "openfga.enabled=true",
	}
	out, err := exec.Command("helm", append(args, extra...)...).CombinedOutput()
	return string(out), err
}

func TestPrerequisiteReminderSendRate(t *testing.T) {
	const cronJob = "templates/cronjob-prerequisite-reminder.yaml"
	enabled := []string{"--set", "prerequisiteReminderCronJob.enabled=true"}

	t.Run("default job rate overrides the ConfigMap", func(t *testing.T) {
		out := render(t, cronJob, enabled...)
		if !strings.Contains(out, "- name: EMAIL_SEND_RATE\n                  value: \"4\"") {
			t.Fatalf("job env must set EMAIL_SEND_RATE=4 by default:\n%s", out)
		}
	})
	t.Run("empty job rate shares the API rate", func(t *testing.T) {
		if out := render(t, cronJob, append(enabled, "--set", "prerequisiteReminderCronJob.sendRate=")...); strings.Contains(out, "EMAIL_SEND_RATE") {
			t.Fatalf("job must take EMAIL_SEND_RATE from the ConfigMap when sendRate is empty:\n%s", out)
		}
	})
	t.Run("null job rate shares the API rate", func(t *testing.T) {
		if out := render(t, cronJob, append(enabled, "--set", "prerequisiteReminderCronJob.sendRate=null")...); strings.Contains(out, "EMAIL_SEND_RATE") {
			t.Fatalf("a null sendRate must fall back to the API rate:\n%s", out)
		}
	})
	apiRateInEnv := append(append([]string{}, enabled...), "--set", "config.EMAIL_SEND_RATE=", "--set", "env[0].name=EMAIL_SEND_RATE", "--set", "env[0].value=2.5")
	t.Run("job rate replaces an API rate set in env", func(t *testing.T) {
		out := render(t, cronJob, apiRateInEnv...)
		if n := strings.Count(out, "name: EMAIL_SEND_RATE"); n != 1 || !strings.Contains(out, "value: \"4\"") {
			t.Fatalf("job env must hold one EMAIL_SEND_RATE, the job's 4, not the API's; found %d:\n%s", n, out)
		}
	})
	t.Run("API rate in env reaches the job when its own rate is empty", func(t *testing.T) {
		out := render(t, cronJob, append(apiRateInEnv, "--set", "prerequisiteReminderCronJob.sendRate=")...)
		if n := strings.Count(out, "name: EMAIL_SEND_RATE"); n != 1 || !strings.Contains(out, "value: \"2.5\"") {
			t.Fatalf("job env must hold the API's EMAIL_SEND_RATE once; found %d:\n%s", n, out)
		}
	})
	t.Run("valueFrom API rate is trusted", func(t *testing.T) {
		render(t, cronJob, append(enabled, "--set", "config.EMAIL_SEND_RATE=", "--set", "env[0].name=EMAIL_SEND_RATE", "--set", "env[0].valueFrom.secretKeyRef.name=s", "--set", "env[0].valueFrom.secretKeyRef.key=k")...)
	})
	for name, args := range map[string][]string{
		"non-numeric job rate": append(enabled, "--set", "prerequisiteReminderCronJob.sendRate=fast"),
		"negative job rate":    append(enabled, "--set", "prerequisiteReminderCronJob.sendRate=-1"),
		"zero job rate":        append(enabled, "--set", "prerequisiteReminderCronJob.sendRate=0"),
		"non-numeric api rate": {"--set", "config.EMAIL_SEND_RATE=fast"},
		"empty api rate":       {"--set", "config.EMAIL_SEND_RATE="},
		"zero api rate":        {"--set", "config.EMAIL_SEND_RATE=0.0"},
		"bad env override":     {"--set", "env[0].name=EMAIL_SEND_RATE", "--set", "env[0].value=fast"},
		"zero env override":    {"--set", "env[0].name=EMAIL_SEND_RATE", "--set", "env[0].value=0"},
	} {
		t.Run(name, func(t *testing.T) {
			if out, err := tryRender(cronJob, args...); err == nil || !strings.Contains(out, "emails per second above zero") {
				t.Fatalf("render must fail on a bad send rate; err = %v\n%s", err, out)
			}
		})
	}
}

func TestReviewerFieldsRequireReviewerRelation(t *testing.T) {
	block := ruleBlock(t, "application-reviewer-fields")
	for _, route := range []string{
		"/mentorship/v1/applications/:id/note",
		"/mentorship/v1/applications/:id/evaluation",
		"/mentorship/v1/applications/:id/mentee-details",
	} {
		if !strings.Contains(block, "- path: "+route+"\n") {
			t.Errorf("reviewer-fields rule is missing %q", route)
		}
	}
	// The applicant holds auditor on their application, so these routes must check reviewer.
	expected := `      execute:
        - authenticator: oidc
        - authorizer: openfga_check
          config:
            values:
              object: 'mentorship_application:{{ "{{- .Request.URL.Captures.id -}}" }}'
              relation: reviewer
        - finalizer: create_jwt`
	if !strings.Contains(block, expected) {
		t.Fatalf("reviewer-fields rule lacks oidc -> openfga reviewer -> create_jwt sequence:\n%s", block)
	}
}

func TestManagementReadsRequireManagerAuthorization(t *testing.T) {
	contents, err := os.ReadFile("templates/ruleset.yaml")
	if err != nil {
		t.Fatalf("read RuleSet: %v", err)
	}
	ruleset := string(contents)
	for _, route := range []string{
		"/mentorship/v1/programs/:id/management-summary",
		"/mentorship/v1/programs/:id/term-management",
	} {
		start := strings.Index(ruleset, route)
		if start < 0 {
			t.Fatalf("RuleSet is missing management route %q", route)
		}
		end := strings.Index(ruleset[start:], "\n    - id:")
		if end < 0 {
			end = len(ruleset) - start
		}
		block := ruleset[start : start+end]
		expected := `      execute:
        - authenticator: oidc
        - authorizer: openfga_check
          config:
            values:
              object: 'mentorship_program:{{ "{{- .Request.URL.Captures.id -}}" }}'
              relation: manager
        - finalizer: create_jwt`
		if !strings.Contains(block, expected) {
			t.Errorf("management route %q lacks oidc -> openfga manager -> create_jwt sequence", route)
		}
	}
}

func TestMentorModuleRoutesAreCoveredByHeimdall(t *testing.T) {
	contents, err := os.ReadFile("templates/ruleset.yaml")
	if err != nil {
		t.Fatalf("read RuleSet: %v", err)
	}
	ruleset := string(contents)
	for _, route := range []string{
		"/mentorship/v1/me/profiles",
		"/mentorship/v1/me/profiles/:profileType",
		"/mentorship/v1/me/applications",
		"/mentorship/v1/me/mentor-programs",
		"/mentorship/v1/mentor-invites/:token/accept",
		"/mentorship/v1/mentor-invites/:token/decline",
		"/mentorship/v1/programs/:programID/terms/:id/applications",
		"/mentorship/v1/applications/:id/withdraw",
		"/mentorship/v1/applications/:id/contacts",
		"/mentorship/v1/applications/:id/contacts/message",
		"/mentorship/v1/applications/:id/note",
		"/mentorship/v1/applications/:id/tasks",
		"/mentorship/v1/tasks/:id/review",
	} {
		if !strings.Contains(ruleset, route) {
			t.Errorf("RuleSet is missing mentor module route %q", route)
		}
	}

	for _, required := range []string{
		"id: rule:lfx:lfx-mentorship-backend:mentor-invites",
		"id: rule:lfx:lfx-mentorship-backend:term-application-create",
		"id: rule:lfx:lfx-mentorship-backend:applications-mentee",
		"id: rule:lfx:lfx-mentorship-backend:application-mentee-contacts",
		"id: rule:lfx:lfx-mentorship-backend:applications-reviewer",
		"id: rule:lfx:lfx-mentorship-backend:application-reviewer-fields",
		"id: rule:lfx:lfx-mentorship-backend:tasks-manager",
	} {
		if !strings.Contains(ruleset, required) {
			t.Errorf("RuleSet is missing mentor module authorization group %q", required)
		}
	}
}

// Hiding and unhiding are program-admin actions, gated by the program writer relation
// rather than the approver-team decision.
func TestProgramVisibilityRequiresProgramWriter(t *testing.T) {
	block := ruleBlock(t, "program-visibility")
	if strings.Count(block, "- path:") != 2 ||
		!strings.Contains(block, "- path: /mentorship/v1/programs/:id/hide\n") ||
		!strings.Contains(block, "- path: /mentorship/v1/programs/:id/unhide\n") {
		t.Errorf("program-visibility rule must cover only hide and unhide:\n%s", block)
	}
	if !strings.Contains(block, "methods: [POST]\n") {
		t.Errorf("program-visibility rule must allow only POST:\n%s", block)
	}
	expected := `      execute:
        - authenticator: oidc
        - authorizer: openfga_check
          config:
            values:
              object: 'mentorship_program:{{ "{{- .Request.URL.Captures.id -}}" }}'
              relation: writer
        - finalizer: create_jwt`
	if !strings.Contains(block, expected) {
		t.Errorf("program-visibility rule lacks oidc -> openfga writer -> create_jwt sequence:\n%s", block)
	}
	if strings.Contains(block, "anonymous_authenticator") || strings.Contains(block, "allow_all") || strings.Contains(block, "mentorship_approver_team") {
		t.Errorf("program-visibility rule must check only the program writer relation:\n%s", block)
	}
}

// The member-management list carries every mentor row's email and LFID in any
// status, invited and declined included, so it is checked on writer: manager
// would also admit the program's mentors.
func TestMemberManagementRequiresProgramWriter(t *testing.T) {
	block := ruleBlock(t, "program-member-management")
	if strings.Count(block, "- path:") != 1 || !strings.Contains(block, "- path: /mentorship/v1/programs/:id/member-management\n") {
		t.Errorf("member-management rule must cover only its route:\n%s", block)
	}
	if !strings.Contains(block, "methods: [GET]\n") {
		t.Errorf("member-management rule must allow only GET:\n%s", block)
	}
	expected := `      execute:
        - authenticator: oidc
        - authorizer: openfga_check
          config:
            values:
              object: 'mentorship_program:{{ "{{- .Request.URL.Captures.id -}}" }}'
              relation: writer
        - finalizer: create_jwt`
	if !strings.Contains(block, expected) {
		t.Errorf("member-management rule lacks oidc -> openfga writer -> create_jwt sequence:\n%s", block)
	}
	if strings.Contains(block, "anonymous_authenticator") || strings.Contains(block, "allow_all") {
		t.Errorf("member-management rule must not admit anonymous or unchecked callers:\n%s", block)
	}
}

func TestMentorCandidatesRequiresProgramWriter(t *testing.T) {
	block := ruleBlock(t, "program-mentor-candidates")
	if strings.Count(block, "- path:") != 1 || !strings.Contains(block, "- path: /mentorship/v1/programs/:id/mentor-candidates\n") {
		t.Errorf("mentor-candidates rule must cover only its route:\n%s", block)
	}
	if !strings.Contains(block, "methods: [GET]\n") {
		t.Errorf("mentor-candidates rule must allow only GET:\n%s", block)
	}
	for _, want := range []string{
		"- authenticator: oidc",
		"- authorizer: openfga_check",
		`object: 'mentorship_program:{{ "{{- .Request.URL.Captures.id -}}" }}'`,
		"relation: writer",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("mentor-candidates rule lacks %q:\n%s", want, block)
		}
	}
	if strings.Contains(block, "anonymous_authenticator") || strings.Contains(block, "allow_all") {
		t.Errorf("mentor-candidates rule must not admit anonymous or unchecked callers:\n%s", block)
	}
}

// The project programs list exposes unpublished programs, so it is checked on
// the project and never admits anonymous or unchecked callers.
func TestProjectProgramsRequiresProjectProgramWriter(t *testing.T) {
	block := ruleBlock(t, "project-programs")
	if strings.Count(block, "- path:") != 1 || !strings.Contains(block, "- path: /mentorship/v1/projects/:project_uid/programs\n") {
		t.Errorf("project-programs rule must cover only its route:\n%s", block)
	}
	if !strings.Contains(block, "methods: [GET]\n") {
		t.Errorf("project-programs rule must allow only GET:\n%s", block)
	}
	expected := `      execute:
        - authenticator: oidc
        - authorizer: openfga_check
          config:
            values:
              object: 'project:{{ "{{- .Request.URL.Captures.project_uid | lower -}}" }}'
              relation: mentorship_program_creator
        - finalizer: create_jwt`
	if !strings.Contains(block, expected) {
		t.Errorf("project-programs rule lacks oidc -> openfga project mentorship_program_creator -> create_jwt sequence:\n%s", block)
	}
	if strings.Contains(block, "anonymous_authenticator") || strings.Contains(block, "allow_all") {
		t.Errorf("project-programs rule must not admit anonymous or unchecked callers:\n%s", block)
	}
}

// The caller's program lists take the user from the principal, so the gateway
// needs only a signed-in user.
func TestMeProgramListsNeedOnlyASignedInUser(t *testing.T) {
	block := ruleBlock(t, "identity-collections")
	for _, route := range []string{
		"/mentorship/v1/me/programs",
		"/mentorship/v1/me/mentor-programs",
	} {
		if !strings.Contains(block, "- path: "+route+"\n") {
			t.Errorf("identity-collections rule is missing %q:\n%s", route, block)
		}
	}
	expected := `      execute:
        - authenticator: oidc
        - authorizer: allow_all
        - finalizer: create_jwt`
	if !strings.Contains(block, expected) {
		t.Errorf("identity-collections rule lacks oidc -> allow_all -> create_jwt sequence:\n%s", block)
	}
	if strings.Contains(block, "anonymous_authenticator") {
		t.Errorf("identity-collections rule must not admit anonymous callers:\n%s", block)
	}
}

// Only the application's mentee may list their contacts and message them; the service further
// requires the application to be accepted or graduated.
func TestApplicationMenteeContactsRequireMenteeRelation(t *testing.T) {
	block := ruleBlock(t, "application-mentee-contacts")
	if strings.Count(block, "- path:") != 2 ||
		!strings.Contains(block, "- path: /mentorship/v1/applications/:id/contacts\n") ||
		!strings.Contains(block, "- path: /mentorship/v1/applications/:id/contacts/message\n") {
		t.Errorf("application-mentee-contacts rule must cover only the contacts routes:\n%s", block)
	}
	if !strings.Contains(block, "methods: [GET, POST]\n") {
		t.Errorf("application-mentee-contacts rule must allow GET and POST only:\n%s", block)
	}
	expected := `      execute:
        - authenticator: oidc
        - authorizer: openfga_check
          config:
            values:
              object: 'mentorship_application:{{ "{{- .Request.URL.Captures.id -}}" }}'
              relation: mentee
        - finalizer: create_jwt`
	if !strings.Contains(block, expected) {
		t.Errorf("application-mentee-contacts rule lacks oidc -> openfga mentee -> create_jwt sequence:\n%s", block)
	}
}

func TestMeProgramMembershipRulesNeedOnlyASignedInUser(t *testing.T) {
	for id, route := range map[string]string{
		"me-program-memberships":         "/mentorship/v1/me/program-memberships",
		"me-program-membership-request":  "/mentorship/v1/me/program-memberships",
		"me-program-membership-withdraw": "/mentorship/v1/me/program-memberships/:id/withdraw",
		"me-program-membership-accept":   "/mentorship/v1/me/program-memberships/:id/accept",
		"me-program-membership-decline":  "/mentorship/v1/me/program-memberships/:id/decline",
		// The service scopes the letter to the caller's own graduated mentee application.
		"me-application-completion-letter": "/mentorship/v1/me/applications/:id/completion-letter",
	} {
		block := ruleBlock(t, id)
		if strings.Count(block, "- path:") != 1 || !strings.Contains(block, "- path: "+route+"\n") {
			t.Errorf("%s rule must cover only %q:\n%s", id, route, block)
		}
		expected := `      execute:
        - authenticator: oidc
        - authorizer: allow_all
        - finalizer: create_jwt`
		if !strings.Contains(withoutContextualizer(block), expected) {
			t.Errorf("%s rule lacks oidc -> allow_all -> create_jwt sequence", id)
		}
		if strings.Contains(block, "anonymous_authenticator") {
			t.Errorf("%s rule must not admit anonymous callers", id)
		}
	}
}

// withoutContextualizer removes the optional oidc_contextualizer step, so a
// rule's base pipeline can be asserted whether or not it runs the contextualizer.
func withoutContextualizer(block string) string {
	return strings.ReplaceAll(block, `        {{- if .Values.app.use_oidc_contextualizer }}
        - contextualizer: oidc_contextualizer
        {{- end }}
`, "")
}

// The handlers behind PUT /me and POST /me/program-memberships read the token's
// email claim, which Heimdall emits only when the pipeline ran the
// oidc_contextualizer (issue #360). It runs on exactly those two routes, each in
// its own rule: every run is an IdP userinfo call that Auth0 limits per user to
// a burst of 10 and 5 a minute, and Self Serve reads several /me routes a page.
func TestRuleSetRunsOIDCContextualizerOnlyOnBootstrapRoutes(t *testing.T) {
	contents, err := os.ReadFile("templates/ruleset.yaml")
	if err != nil {
		t.Fatalf("read RuleSet: %v", err)
	}
	ruleset := string(contents)
	const contextualizer = `        {{- if .Values.app.use_oidc_contextualizer }}
        - contextualizer: oidc_contextualizer
        {{- end }}
        - authorizer: allow_all`
	for id, want := range map[string]struct{ method, path string }{
		"identity-bootstrap":            {"PUT", "/mentorship/v1/me"},
		"me-program-membership-request": {"POST", "/mentorship/v1/me/program-memberships"},
	} {
		block := ruleBlock(t, id)
		if !strings.Contains(block, "methods: ["+want.method+"]\n") || strings.Count(block, "- path:") != 1 || !strings.Contains(block, "- path: "+want.path+"\n") {
			t.Errorf("rule %q must match only %s %s:\n%s", id, want.method, want.path, block)
		}
		if !strings.Contains(block, "- authenticator: oidc\n"+contextualizer) {
			t.Errorf("rule %q lacks oidc -> oidc_contextualizer -> allow_all:\n%s", id, block)
		}
	}
	if got := strings.Count(ruleset, "contextualizer: oidc_contextualizer"); got != 2 {
		t.Errorf("oidc_contextualizer appears %d times; want 2", got)
	}
	// The other /me rules read no claim and must not spend the user's userinfo budget.
	for _, id := range []string{"identity", "identity-collections", "me-program-memberships"} {
		if strings.Contains(ruleBlock(t, id), "- contextualizer: oidc_contextualizer") {
			t.Errorf("rule %q runs the oidc_contextualizer; only the two bootstrap routes may", id)
		}
	}
	// /me is split by method, so the two rules together still cover every verb the API serves.
	if block := ruleBlock(t, "identity"); !strings.Contains(block, "methods: [GET, PATCH, DELETE]\n") || !strings.Contains(block, "- path: /mentorship/v1/me\n") {
		t.Errorf("identity rule must cover GET, PATCH and DELETE on /mentorship/v1/me:\n%s", block)
	}
	if block := ruleBlock(t, "me-program-memberships"); !strings.Contains(block, "methods: [GET]\n") {
		t.Errorf("me-program-memberships rule must cover only GET:\n%s", block)
	}
}
