package antigravity

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/testutil/fakecli"
)

func TestAuthenticationStatusReadsEachStateAgyReports(t *testing.T) {
	t.Parallel()
	keyMissing := `modelProvider is set to "gemini" in settings.json, but the GEMINI_API_KEY environment variable is not set.`
	for name, test := range map[string]struct {
		script    string
		want      AuthStatus
		signedOut bool
		failed    bool
	}{
		"account":     {script: "echo 'Signed in as ada@example.com (Google OAuth).'", want: AuthStatus{Authenticated: true, Account: "ada@example.com"}},
		"api key":     {script: "echo 'Signed in via Gemini API key (GEMINI_API_KEY).'", want: AuthStatus{Authenticated: true, APIKey: true}},
		"signed out":  {script: "echo \"Error: not signed in; run 'agy login' to sign in\" >&2; exit 1", want: AuthStatus{Detail: "not signed in"}, signedOut: true},
		"key missing": {script: "echo 'Error: " + keyMissing + "' >&2; exit 1", want: AuthStatus{Detail: keyMissing}},
		"broken":      {script: "echo 'flags provided but not defined' >&2; exit 2", failed: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			binary := fakecli.Write(t, filepath.Join(t.TempDir(), "agy"), "#!/bin/sh\n[ \"$*\" = 'login --status' ] || exit 9\n"+test.script+"\n")
			got, err := AuthenticationStatus(t.Context(), CLI{Binary: binary})
			if (err != nil) != test.failed || got != test.want || got.SignedOut() != test.signedOut {
				t.Fatalf("status = %+v (signed out %v), %v, want %+v", got, got.SignedOut(), err, test.want)
			}
		})
	}
	if _, err := AuthenticationStatus(t.Context(), CLI{Binary: filepath.Join(t.TempDir(), "agy")}); err == nil {
		t.Fatal("an agy that is not installed is not one signed out")
	}
}

func TestAStatusCheckThatRunsOutOfTimeIsNotSignedOut(t *testing.T) {
	t.Parallel()
	binary := fakecli.Write(t, filepath.Join(t.TempDir(), "agy"), "#!/bin/sh\nexec sleep 30\n")
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if status, err := AuthenticationStatus(ctx, CLI{Binary: binary}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("status = %+v, %v, want the deadline", status, err)
	}
}

func TestAuthenticateSignsInAndChecks(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	marker := filepath.Join(directory, "signed-in")
	binary := fakecli.Write(t, filepath.Join(directory, "agy"), "#!/bin/sh\n"+
		"if [ \"$*\" = login ]; then : > '"+marker+"'; exit 0; fi\n"+
		"[ -f '"+marker+"' ] || exit 1\necho 'Signed in as ada@example.com (Google OAuth).'\n")
	if status, err := AuthenticationStatus(t.Context(), CLI{Binary: binary}); err != nil || !status.SignedOut() {
		t.Fatalf("before: %+v, %v", status, err)
	}
	if status, err := Authenticate(t.Context(), CLI{Binary: binary}); err != nil || status.Account != "ada@example.com" {
		t.Fatalf("after: %+v, %v", status, err)
	}
	declined := fakecli.Write(t, filepath.Join(directory, "declined"), "#!/bin/sh\necho 'Error: login cancelled' >&2\nexit 1\n")
	if _, err := Authenticate(t.Context(), CLI{Binary: declined}); err == nil || !strings.Contains(err.Error(), "login cancelled") {
		t.Fatalf("a cancelled sign-in = %v", err)
	}
}
