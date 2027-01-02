//go:build integration

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/ai-workkit/deploy-check/internal/pgtest"
	"github.com/ai-workkit/deploy-check/rollback"
	"github.com/ai-workkit/deploy-check/run"
)

// TestRollbackCheckOnPostgres는 빌드한 실행 파일을 README의 명령 그대로 실제 Postgres와 데모 서비스에 이어 돌린다.
// 버전마다의 답은 rollback의 TestPostgresReleases가 모두 본다.
func TestRollbackCheckOnPostgres(t *testing.T) {
	ctx := t.Context()
	bin := t.TempDir()
	if out, err := exec.CommandContext(ctx, "go", "build", "-o", bin, ".", "../demo").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	server, err := pgtest.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := server.Close(); err != nil {
			t.Error(err)
		}
	})
	const template = "rollback_template"
	if err := server.RollbackTemplate(ctx, template); err != nil {
		t.Fatal(err)
	}
	databases := func() string {
		t.Helper()
		conn, err := pgx.Connect(ctx, server.SuperURL)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close(ctx) }()
		var names string
		if err := conn.QueryRow(ctx, "SELECT string_agg(datname, ' ' ORDER BY datname) FROM pg_database").Scan(&names); err != nil {
			t.Fatal(err)
		}
		return names
	}
	before := databases()

	// 서버는 비밀번호를 보지 않는다. 접속 URL이 출력이나 기록으로 새는지 보려고 넣는다.
	const password = "url-password"
	withPassword := func(url string) string { return strings.Replace(url, "@", ":"+password+"@", 1) }

	for _, tc := range []struct {
		name, release, newVersion, stores string
		migration                         bool
		code                              int
		verdict                           run.Verdict
		reason                            run.Reason
		meaning                           string
	}{
		{"safe change", "add-column", "v2", "postgres", true, exitPass, run.Pass, "", "되돌려도 됨"},
		{"breaking change", "rename-column", "v2", "postgres", true, exitFail, run.Fail, "", "되돌리면 깨짐"},
		{"same version", "base", "v1", "postgres", false, exitPass, run.Pass, "", "되돌려도 됨"},
		{"unchecked store", "add-column", "v2", "postgres,cache", true, exitUndecidable, run.Undecidable, run.StoreUnsupported, "확인 못 함"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := t.TempDir()
			demo := filepath.Join(bin, "demo")
			args := []string{
				"rollback-check", "--requests", "../../rollback/testdata/requests/demo.yaml", "--db-template", template,
				"--stores", tc.stores, "--old-version", "v1", "--target-version", tc.newVersion,
				"--bot-version", "0.2.0", "--trigger", "human", "--data-scope", "internal", "--out", out,
			}
			if tc.migration {
				args = append(args, "--migration", filepath.Join("../../demo/pgstore/releases", tc.release+".sql"))
			}
			args = append(args, "--", demo, "--addr", "127.0.0.1:0", "--version", "v1", "--release", "base",
				"--", demo, "--addr", "127.0.0.1:0", "--version", tc.newVersion, "--release", tc.release)
			cmd := exec.CommandContext(ctx, filepath.Join(bin, "deploycheck"), args...)
			cmd.Env = append(os.Environ(), adminURLEnv+"="+withPassword(server.AdminURL), runURLEnv+"="+withPassword(server.RunURL))
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			var exit *exec.ExitError
			if err := cmd.Run(); err != nil && !errors.As(err, &exit) {
				t.Fatal(err)
			}
			if code := cmd.ProcessState.ExitCode(); code != tc.code || stderr.Len() != 0 {
				t.Fatalf("code = %d, want %d, stdout = %q, stderr = %q", code, tc.code, stdout.String(), stderr.String())
			}
			if want := "verdict: " + string(tc.verdict) + reasonSuffix(tc.reason) + "\n" + tc.meaning + "\n"; !strings.HasPrefix(stdout.String(), want) {
				t.Errorf("stdout = %q, want prefix %q", stdout.String(), want)
			}

			data, err := os.ReadFile(filepath.Join(out, rollbackFile))
			if err != nil {
				t.Fatal(err)
			}
			var report rollback.Report
			if err := json.Unmarshal(data, &report); err != nil {
				t.Fatal(err)
			}
			if report.Verdict != tc.verdict || report.Reason != tc.reason || len(report.Checks) != 8 || len(report.CleanupErrors) != 0 {
				t.Errorf("rollback.json = %s", data)
			}
			spans := readSpans(t, out)
			if len(spans) != 1 || !strings.Contains(spans[0], `"bot.task_key":"demo@`+tc.newVersion+`"`) {
				t.Errorf("spans = %q", spans)
			}
			if strings.Contains(stdout.String()+string(data)+spans[0], password) {
				t.Error("접속 URL의 비밀번호가 출력이나 기록에 있음")
			}
			if after := databases(); after != before {
				t.Errorf("databases = %q, want %q", after, before)
			}
		})
	}
}
