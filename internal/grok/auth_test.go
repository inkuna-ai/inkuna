package grok

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/testutil/fakecli"
)

func TestAuthenticationStatusReadsEachStateGrokReports(t *testing.T) {
	t.Parallel()
	signedInJSON := `{"status":"authenticated","isAuthenticated":true,"hasAccessToken":true,"hasRefreshToken":true,"userInfo":{"email":"ada@example.com","firstName":"Ada","lastName":"Lovelace"}}`
	nameOnlyJSON := `{"status":"authenticated","isAuthenticated":true,"userInfo":{"firstName":"Ada","lastName":"Lovelace"}}`
	signedOutJSON := `{"status":"unauthenticated","isAuthenticated":false,"hasAccessToken":false,"hasRefreshToken":false,"message":"Not logged in"}`

	for name, test := range map[string]struct {
		script    string
		env       []string
		want      AuthStatus
		signedOut bool
		failed    bool
	}{
		"account": {
			script: "printf '%s\\n' '" + signedInJSON + "'",
			env:    []string{},
			want:   AuthStatus{Authenticated: true, Account: "ada@example.com"},
		},
		"account name fallback": {
			script: "printf '%s\\n' '" + nameOnlyJSON + "'",
			env:    []string{},
			want:   AuthStatus{Authenticated: true, Account: "Ada Lovelace"},
		},
		"signed out exit 0": {
			script:    "printf '%s\\n' '" + signedOutJSON + "'",
			env:       []string{},
			want:      AuthStatus{Detail: "not signed in"},
			signedOut: true,
		},
		"signed out exit 1 with json": {
			script:    "printf '%s\\n' '" + signedOutJSON + "'; exit 1",
			env:       []string{},
			want:      AuthStatus{Detail: "not signed in"},
			signedOut: true,
		},
		"api key fallback": {
			script: "printf '%s\\n' '" + signedOutJSON + "'",
			env:    []string{"XAI_API_KEY=xai-secret"},
			want:   AuthStatus{Authenticated: true, APIKey: true},
		},
		"account wins over api key": {
			script: "printf '%s\\n' '" + signedInJSON + "'",
			env:    []string{"XAI_API_KEY=xai-secret"},
			want:   AuthStatus{Authenticated: true, Account: "ada@example.com"},
		},
		"blank api key stays signed out": {
			script:    "printf '%s\\n' '" + signedOutJSON + "'",
			env:       []string{"XAI_API_KEY=   "},
			want:      AuthStatus{Detail: "not signed in"},
			signedOut: true,
		},
		"warning before json": {
			script: "echo 'warning: telemetry disabled' >&2; printf '%s\\n' '" + signedInJSON + "'",
			env:    []string{},
			want:   AuthStatus{Authenticated: true, Account: "ada@example.com"},
		},
		"invalid json": {
			script: "echo 'not json'",
			env:    []string{"XAI_API_KEY=xai-secret"},
			failed: true,
		},
		"broken cli": {
			script: "echo 'unknown command' >&2; exit 2",
			env:    []string{"XAI_API_KEY=xai-secret"},
			failed: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			binary := fakecli.Write(t, filepath.Join(t.TempDir(), "grok"), "#!/bin/sh\n[ \"$*\" = 'whoami --format json' ] || exit 9\n"+test.script+"\n")
			got, err := AuthenticationStatus(t.Context(), CLI{Binary: binary, Environment: test.env})
			if (err != nil) != test.failed || got != test.want || got.SignedOut() != test.signedOut {
				t.Fatalf("status = %+v (signed out %v), %v, want %+v (signedOut=%v failed=%v)", got, got.SignedOut(), err, test.want, test.signedOut, test.failed)
			}
		})
	}
	if _, err := AuthenticationStatus(t.Context(), CLI{Binary: filepath.Join(t.TempDir(), "grok"), Environment: []string{"XAI_API_KEY=xai-secret"}}); err == nil {
		t.Fatal("a grok that is not installed must not report signed in even with XAI_API_KEY")
	}
}

func TestVersionParsesGrokVersionOutput(t *testing.T) {
	t.Parallel()
	binary := fakecli.Write(t, filepath.Join(t.TempDir(), "grok"), "#!/bin/sh\n[ \"$*\" = 'version' ] || exit 9\necho 'grok 2.0.31 (6601fc1d2a9d, public 1.0.122) [unified]'\n")
	version, err := Version(t.Context(), CLI{Binary: binary, Environment: []string{}})
	if err != nil || version != "2.0.31" {
		t.Fatalf("Version = %q, %v; want 2.0.31", version, err)
	}
}

func TestAStatusCheckThatRunsOutOfTimeIsNotSignedOut(t *testing.T) {
	t.Parallel()
	binary := fakecli.Write(t, filepath.Join(t.TempDir(), "grok"), "#!/bin/sh\nexec sleep 30\n")
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if status, err := AuthenticationStatus(ctx, CLI{Binary: binary, Environment: []string{}}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("status = %+v, %v, want the deadline", status, err)
	}
}

func TestAuthenticateSignsInAndChecks(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	marker := filepath.Join(directory, "signed-in")
	binary := fakecli.Write(t, filepath.Join(directory, "grok"), "#!/bin/sh\n"+
		"if [ \"$*\" = login ]; then : > '"+marker+"'; exit 0; fi\n"+
		"if [ -f '"+marker+"' ]; then printf '%s\\n' '{\"status\":\"authenticated\",\"isAuthenticated\":true,\"userInfo\":{\"email\":\"ada@example.com\"}}'; exit 0; fi\n"+
		"printf '%s\\n' '{\"status\":\"unauthenticated\",\"isAuthenticated\":false,\"message\":\"Not logged in\"}'\n")
	if status, err := AuthenticationStatus(t.Context(), CLI{Binary: binary, Environment: []string{}}); err != nil || !status.SignedOut() {
		t.Fatalf("before: %+v, %v", status, err)
	}
	if status, err := Authenticate(t.Context(), CLI{Binary: binary, Environment: []string{}}); err != nil || status.Account != "ada@example.com" {
		t.Fatalf("after: %+v, %v", status, err)
	}
	declined := fakecli.Write(t, filepath.Join(directory, "declined"), "#!/bin/sh\necho 'Error: login cancelled' >&2\nexit 1\n")
	if _, err := Authenticate(t.Context(), CLI{Binary: declined, Environment: []string{}}); err == nil || !strings.Contains(err.Error(), "login cancelled") {
		t.Fatalf("a cancelled sign-in = %v", err)
	}
}

func TestCheckPlatformWithEvaluatesEachPlatformAndLibc(t *testing.T) {
	t.Parallel()
	noBin := func(string) (string, error) { return "", errors.New("not found") }
	for name, test := range map[string]struct {
		goos      string
		lddOut    string
		lddErr    error
		getconf   string
		muslFile  bool
		wantError string
	}{
		"macOS":   {goos: "darwin"},
		"Windows": {goos: "windows"},
		"FreeBSD": {goos: "freebsd", wantError: "not supported on freebsd"},
		"Linux glibc 2.39": {
			goos:   "linux",
			lddOut: "ldd (Ubuntu GLIBC 2.39-0ubuntu8.3) 2.39\nCopyright (C) 2024 Free Software Foundation, Inc.\n",
		},
		"Linux glibc 2.28 exact minimum": {
			goos:   "linux",
			lddOut: "ldd (Debian GLIBC 2.28-10+deb10u2) 2.28\n",
		},
		"Linux glibc 2.27 too old": {
			goos:      "linux",
			lddOut:    "ldd (Ubuntu GLIBC 2.27-3ubuntu1.6) 2.27\n",
			wantError: "glibc 2.28 or later (found glibc 2.27)",
		},
		"Linux musl via ldd exit 1": {
			goos:      "linux",
			lddOut:    "musl libc (x86_64)\nVersion 1.2.5\nDynamic Program Loader\n",
			lddErr:    errors.New("exit status 1"),
			wantError: "musl libc",
		},
		"Linux glibc via getconf fallback": {
			goos:    "linux",
			getconf: "glibc 2.35\n",
		},
		"Linux old glibc via getconf fallback": {
			goos:      "linux",
			getconf:   "glibc 2.26\n",
			wantError: "glibc 2.28 or later (found glibc 2.26)",
		},
		"Linux musl via loader file fallback": {
			goos:      "linux",
			muslFile:  true,
			wantError: "musl libc",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			lookPath := func(bin string) (string, error) {
				if bin == "ldd" && test.lddOut != "" {
					return "/usr/bin/ldd", nil
				}
				if bin == "getconf" && test.getconf != "" {
					return "/usr/bin/getconf", nil
				}
				return noBin(bin)
			}
			run := func(path string, args ...string) ([]byte, error) {
				if path == "/usr/bin/ldd" {
					return []byte(test.lddOut), test.lddErr
				}
				if path == "/usr/bin/getconf" {
					return []byte(test.getconf), nil
				}
				return nil, errors.New("unexpected command")
			}
			err := CheckPlatformWith(test.goos, lookPath, run, func() bool { return test.muslFile })
			if test.wantError == "" {
				if err != nil {
					t.Fatalf("CheckPlatformWith() = %v, want nil", err)
				}
				return
			}
			var unsupported UnsupportedPlatformError
			if !errors.As(err, &unsupported) || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("CheckPlatformWith() = %v, want UnsupportedPlatformError containing %q", err, test.wantError)
			}
		})
	}
}
