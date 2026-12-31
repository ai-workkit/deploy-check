package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ai-workkit/deploy-check/compare"
	"github.com/ai-workkit/deploy-check/rollback"
	"github.com/ai-workkit/deploy-check/run"
)

type rollbackRunner = func(context.Context, rollback.Config) (rollback.Report, error)

func rollbackArgs(t *testing.T, out string, extra ...string) []string {
	t.Helper()
	return append([]string{
		"--requests", requestsFile(t, "GET"), "--db-template", "demo_template", "--stores", "postgres,cache",
		"--old-version", "v1", "--target-version", "v2",
		"--bot-version", "0.2.0", "--trigger", "human", "--data-scope", "internal", "--out", out,
	}, extra...)
}

func invokeRollback(args []string, r rollbackRunner) call {
	var stdout, stderr bytes.Buffer
	code := checkRollback(context.Background(), args, func(k string) string { return testEnv[k] }, &stdout, &stderr, r)
	return call{code, stdout.String(), stderr.String()}
}

func TestRollbackCheckCommand(t *testing.T) {
	sql := filepath.Join(t.TempDir(), "a.sql")
	if err := os.WriteFile(sql, []byte("SELECT 1"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		verdict run.Verdict
		reason  run.Reason
		code    int
		meaning string
	}{
		{run.Pass, "", exitPass, "되돌려도 됨"},
		{run.Fail, "", exitFail, "되돌리면 깨짐"},
		{run.Undecidable, run.StoreUnsupported, exitUndecidable, "확인 못 함"},
	} {
		t.Run(string(tc.verdict), func(t *testing.T) {
			out := t.TempDir()
			var got rollback.Config
			res := invokeRollback(rollbackArgs(t, out, "--migration", sql, "--migration", sql, "--", "old", "-a", "--", "new", "--out", "x"),
				func(_ context.Context, c rollback.Config) (rollback.Report, error) {
					got = c
					return rollback.Report{
						Service: "demo", OldVersion: c.OldVersion, TargetVersion: c.TargetVersion, RequestsDigest: c.Requests.Digest,
						Migrations: c.Migrations, Repeat: c.Repeat, Verdict: tc.verdict, Reason: tc.reason,
						Checks: []rollback.Check{{Phase: rollback.Mixed, Version: "old", RequestResult: compare.RequestResult{
							Name: "a", Verdict: run.Fail,
							Differences: []compare.Difference{{Field: "body:/x", Part: "value", Primary: "p", Candidate: "\n::error::secret-value"}},
						}}},
						CleanupErrors: []string{"DB 삭제 실패"},
					}, nil
				})
			if res.code != tc.code || !strings.HasPrefix(res.stdout, "verdict: "+string(tc.verdict)) || !strings.Contains(res.stdout, "\n"+tc.meaning+"\n") {
				t.Fatalf("%+v", res)
			}
			// 대상이 만든 값은 CI 명령으로 읽히지 않아야 한다.
			if strings.Contains(res.stdout, "\n::") {
				t.Errorf("stdout = %q", res.stdout)
			}
			if !strings.Contains(res.stderr, "db-sweep") {
				t.Errorf("stderr = %q", res.stderr)
			}
			if !slices.Equal(got.Old, []string{"old", "-a"}) || !slices.Equal(got.New, []string{"new", "--out", "x"}) ||
				!slices.Equal(got.Stores, []string{"postgres", "cache"}) || len(got.Migrations) != 2 || got.Repeat != 2 ||
				got.AdminURL != testAdminURL || got.RunURL != testRunURL || got.Template != "demo_template" {
				t.Errorf("config = %+v", got)
			}
			data, err := os.ReadFile(filepath.Join(out, "rollback.json"))
			if err != nil {
				t.Fatal(err)
			}
			var report rollback.Report
			if err := json.Unmarshal(data, &report); err != nil || report.Verdict != tc.verdict {
				t.Errorf("%v: %s", err, data)
			}
			spans := readSpans(t, out)
			if len(spans) != 1 || strings.Contains(spans[0], "secret-value") {
				t.Fatalf("spans = %q", spans)
			}
			for _, want := range []string{
				`"bot.deploy_check.kind":"rollback"`, `"bot.deploy_check.old_version":"v1"`, `"bot.deploy_check.migration_count":2`,
				`"bot.deploy_check.difference_count":1`, `"bot.deploy_check.cleanup":"failed"`, `"bot.task_key":"demo@v2"`,
			} {
				if !strings.Contains(spans[0], want) {
					t.Errorf("%s 없음: %s", want, spans[0])
				}
			}
		})
	}
}

// 실행하지 못한 호출은 이전 통과 결과를 지우고 아무것도 남기지 않는다.
func TestRollbackCheckUsage(t *testing.T) {
	programs := []string{"--", "old", "--", "new"}
	for name, extra := range map[string][]string{
		"프로그램 없음":   nil,
		"새 버전 없음":   {"--", "old"},
		"빈 새 버전":    {"--", "old", "--"},
		"빈 옛 버전":    {"--", "--", "new"},
		"남는 인자":     append([]string{"stray"}, programs...),
		"모르는 플래그":   append([]string{"--unknown"}, programs...),
		"모르는 저장소":   append([]string{"--stores", "postgres,redis"}, programs...),
		"저장소를 안 적음": append([]string{"--stores", ""}, programs...),
		"고객 데이터":    append([]string{"--data-scope", "customer"}, programs...),
		"없는 이전 파일":  append([]string{"--migration", "none.sql"}, programs...),
		"읽기만 있음":    programs,
	} {
		t.Run(name, func(t *testing.T) {
			out := t.TempDir()
			if err := os.WriteFile(filepath.Join(out, "rollback.json"), []byte("old"), 0o600); err != nil {
				t.Fatal(err)
			}
			got := invokeRollback(rollbackArgs(t, out, extra...), rollback.Run)
			if got.code != exitUsage || got.stdout != "" {
				t.Errorf("%+v", got)
			}
			entries, err := os.ReadDir(out)
			if err != nil || !reflect.DeepEqual(entries, []os.DirEntry{}) {
				t.Errorf("남은 파일 %v, %v", entries, err)
			}
		})
	}
}
